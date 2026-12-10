// Package rebuild provides a zero-query-gap protocol for rebuilding a Bleve
// index while real-time writes continue.
//
// The old index remains the only member of the serving alias during the whole
// rebuild, so writes are immediately searchable. Writes made through the
// Coordinator are also applied to the shadow rebuild index. At cutover a
// short coordinator lock makes the final incremental catch-up and the atomic
// IndexAlias.Swap happen without a writer crossing the boundary. The alias
// then points only at the rebuilt index; readers never see an empty or
// half-swapped generation.
package rebuild

import (
	"context"
	"errors"
	"fmt"
	"sync"

	bleve "github.com/blevesearch/bleve/v2"
)

// Change is one ordered source change used to catch a rebuild up after its
// initial snapshot.
type Change struct {
	Seq     uint64
	ID      string
	Doc     any
	Deleted bool
}

// Source is the authoritative table or change log used by a full rebuild.
type Source interface {
	// LoadAll emits one consistent full snapshot and returns its high-water
	// sequence.
	LoadAll(ctx context.Context, emit func(id string, doc any) error) (uint64, error)

	// ChangesAfter returns changes with sequence greater than after and the
	// current source high-water sequence.
	ChangesAfter(ctx context.Context, after uint64) ([]Change, uint64, error)
}

// IndexFactory creates the empty rebuilt index. The mapping must be compatible
// with the serving index.
type IndexFactory func() (bleve.Index, error)

// Coordinator serializes write routing and the final rebuild cutover.
type Coordinator struct {
	alias   bleve.IndexAlias
	current bleve.Index
	active  bleve.Index

	mu      sync.Mutex
	rebuild bleve.Index
}

// NewCoordinator wraps an existing serving index in a single-index alias.
func NewCoordinator(current bleve.Index) *Coordinator {
	return &Coordinator{
		alias:   bleve.NewIndexAlias(current),
		current: current,
		active:  current,
	}
}

// Alias returns the searchable alias. It always contains exactly one index
// after construction and after a completed Rebuild.
func (c *Coordinator) Alias() bleve.IndexAlias {
	return c.alias
}

// Search searches the current serving generation.
func (c *Coordinator) Search(req *bleve.SearchRequest) (*bleve.SearchResult, error) {
	return c.alias.Search(req)
}

// Index writes a document to the active generation and, while a rebuild is
// in progress, to the shadow rebuild index as well.
func (c *Coordinator) Index(id string, doc any) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if err := c.active.Index(id, doc); err != nil {
		return err
	}
	if c.rebuild != nil && c.rebuild != c.active {
		if err := c.rebuild.Index(id, doc); err != nil {
			return fmt.Errorf("shadow rebuild index %s: %w", id, err)
		}
	}
	return nil
}

// Delete removes a document from the active generation and the shadow rebuild
// when one is running.
func (c *Coordinator) Delete(id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if err := c.active.Delete(id); err != nil {
		return err
	}
	if c.rebuild != nil && c.rebuild != c.active {
		if err := c.rebuild.Delete(id); err != nil {
			return fmt.Errorf("shadow rebuild delete %s: %w", id, err)
		}
	}
	return nil
}

// Batch submits a batch to the active generation and, during rebuild, to the
// shadow index as well.
func (c *Coordinator) Batch(batch *bleve.Batch) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if err := c.active.Batch(batch); err != nil {
		return err
	}
	if c.rebuild != nil && c.rebuild != c.active {
		if err := c.rebuild.Batch(batch); err != nil {
			return fmt.Errorf("shadow rebuild batch: %w", err)
		}
	}
	return nil
}

// Active returns the index currently receiving writes after the last cutover.
func (c *Coordinator) Active() bleve.Index {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.active
}

// Rebuild builds a replacement index from source, replays incremental changes,
// shadows coordinator writes, and atomically swaps the alias at the end.
func (c *Coordinator) Rebuild(ctx context.Context, source Source, newIndex IndexFactory) error {
	if source == nil {
		return errors.New("rebuild: source is required")
	}
	if newIndex == nil {
		return errors.New("rebuild: index factory is required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	rebuild, err := newIndex()
	if err != nil {
		return fmt.Errorf("create rebuild index: %w", err)
	}

	c.mu.Lock()
	c.rebuild = rebuild
	c.mu.Unlock()

	cleanupFailedRebuild := func() {
		c.mu.Lock()
		if c.rebuild == rebuild {
			c.rebuild = nil
		}
		c.mu.Unlock()
		_ = rebuild.Close()
	}

	watermark, err := source.LoadAll(ctx, func(id string, doc any) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return rebuild.Index(id, doc)
	})
	if err != nil {
		cleanupFailedRebuild()
		return fmt.Errorf("load rebuild snapshot: %w", err)
	}

	if err := c.catchUp(ctx, source, rebuild, &watermark, false); err != nil {
		cleanupFailedRebuild()
		return err
	}

	// The cutover lock is the boundary barrier. Coordinator writes cannot
	// observe a half-swapped state, and the final source delta is applied to
	// the replacement before the atomic alias swap.
	c.mu.Lock()
	defer c.mu.Unlock()

	if err := c.catchUp(ctx, source, rebuild, &watermark, true); err != nil {
		c.rebuild = nil
		_ = rebuild.Close()
		return err
	}

	c.alias.Swap([]bleve.Index{rebuild}, []bleve.Index{c.current})
	c.current = rebuild
	c.active = rebuild
	c.rebuild = nil
	return nil
}

func (c *Coordinator) catchUp(ctx context.Context, source Source, rebuild bleve.Index,
	watermark *uint64, finalPass bool) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		changes, nextWatermark, err := source.ChangesAfter(ctx, *watermark)
		if err != nil {
			return fmt.Errorf("read changes after %d: %w", *watermark, err)
		}
		for _, change := range changes {
			if change.Deleted {
				if err := rebuild.Delete(change.ID); err != nil {
					return fmt.Errorf("replay delete %s: %w", change.ID, err)
				}
			} else if err := rebuild.Index(change.ID, change.Doc); err != nil {
				return fmt.Errorf("replay change %s: %w", change.ID, err)
			}
		}
		if nextWatermark <= *watermark {
			return nil
		}
		*watermark = nextWatermark
		if finalPass {
			// One more read under the cutover lock catches changes produced
			// while the preceding asynchronous catch-up was running.
			continue
		}
	}
}
