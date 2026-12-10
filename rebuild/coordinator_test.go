package rebuild

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	bleve "github.com/blevesearch/bleve/v2"
	"github.com/blevesearch/bleve/v2/mapping"
)

const testOrderField = "order_id"

func testMapping() mapping.IndexMapping {
	mapping := bleve.NewIndexMapping()
	fieldMapping := bleve.NewIntegerFieldMapping()
	fieldMapping.Name = testOrderField
	documentMapping := bleve.NewDocumentMapping()
	documentMapping.AddFieldMappingsAt(testOrderField, fieldMapping)
	mapping.DefaultMapping = documentMapping
	return mapping
}

type memorySource struct {
	mu        sync.Mutex
	changes   []Change
	nextSeq   uint64
	blockAt   int
	started   chan struct{}
	release   chan struct{}
	startOnce sync.Once
}

func newMemorySource(blockAt int) *memorySource {
	return &memorySource{
		blockAt: blockAt,
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
}

func (s *memorySource) add(id string, orderID int64) Change {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextSeq++
	change := Change{
		Seq: s.nextSeq,
		ID:  id,
		Doc: map[string]any{testOrderField: orderID},
	}
	s.changes = append(s.changes, change)
	return change
}

func (s *memorySource) LoadAll(ctx context.Context, emit func(id string, doc any) error) (uint64, error) {
	s.mu.Lock()
	snapshot := append([]Change(nil), s.changes...)
	blockAt := s.blockAt
	s.mu.Unlock()

	for i, change := range snapshot {
		if blockAt >= 0 && i == blockAt {
			s.startOnce.Do(func() { close(s.started) })
			select {
			case <-s.release:
			case <-ctx.Done():
				return 0, ctx.Err()
			}
		}
		if err := emit(change.ID, change.Doc); err != nil {
			return 0, err
		}
	}
	if len(snapshot) == 0 {
		return 0, nil
	}
	return snapshot[len(snapshot)-1].Seq, nil
}

func (s *memorySource) ChangesAfter(_ context.Context, after uint64) ([]Change, uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var changes []Change
	for _, change := range s.changes {
		if change.Seq > after {
			changes = append(changes, change)
		}
	}
	return changes, s.nextSeq, nil
}

func exactOrder(t *testing.T, idx bleve.Index, id string, orderID int64) {
	t.Helper()
	query := bleve.NewIntegerExactQuery(orderID)
	query.SetField(testOrderField)
	result, err := idx.Search(bleve.NewSearchRequestOptions(query, 10, 0, false))
	if err != nil {
		t.Fatalf("search %s: %v", id, err)
	}
	if result.Total != 1 || len(result.Hits) != 1 || result.Hits[0].ID != id {
		t.Fatalf("exact %s (%d): total=%d hits=%+v", id, orderID, result.Total, result.Hits)
	}
}

func TestRebuildWritesRemainVisibleAndCutoverIsStable(t *testing.T) {
	t.Parallel()

	oldPath := filepath.Join(t.TempDir(), "old-index")
	oldIndex, err := bleve.New(oldPath, testMapping())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = oldIndex.Close() })

	const seedCount = 200
	source := newMemorySource(50)
	seedMin := int64(9007199254740900)
	for i := 0; i < seedCount; i++ {
		id := fmt.Sprintf("seed-%04d", i)
		orderID := seedMin + int64(i)
		if err := oldIndex.Index(id, map[string]any{testOrderField: orderID}); err != nil {
			t.Fatal(err)
		}
		source.add(id, orderID)
	}

	coordinator := NewCoordinator(oldIndex)
	t.Cleanup(func() { _ = coordinator.Active().Close() })

	rebuildErr := make(chan error, 1)
	go func() {
		rebuildErr <- coordinator.Rebuild(context.Background(), source, func() (bleve.Index, error) {
			rebuildPath := filepath.Join(t.TempDir(), fmt.Sprintf("rebuild-%d", time.Now().UnixNano()))
			return bleve.New(rebuildPath, testMapping())
		})
	}()

	select {
	case <-source.started:
	case <-time.After(5 * time.Second):
		t.Fatal("rebuild did not reach blocked snapshot point")
	}

	const liveCount = 100
	liveMin := int64(9100000000000000)
	var writers sync.WaitGroup
	var writeMu sync.Mutex
	var writeFailures []error
	for i := 0; i < liveCount; i++ {
		writers.Add(1)
		go func(i int) {
			defer writers.Done()
			id := fmt.Sprintf("live-%04d", i)
			orderID := liveMin + int64(i)
			if err := coordinator.Index(id, map[string]any{testOrderField: orderID}); err != nil {
				writeMu.Lock()
				writeFailures = append(writeFailures, err)
				writeMu.Unlock()
			}
		}(i)
	}
	writers.Wait()
	if len(writeFailures) != 0 {
		t.Fatalf("concurrent writes failed: %v", writeFailures[0])
	}

	// The rebuild is still blocked here. All live writes must already be
	// served by the old generation through the alias.
	for i := 0; i < liveCount; i++ {
		id := fmt.Sprintf("live-%04d", i)
		exactOrder(t, coordinator.Alias(), id, liveMin+int64(i))
	}
	for i := 0; i < seedCount; i += 25 {
		id := fmt.Sprintf("seed-%04d", i)
		exactOrder(t, coordinator.Alias(), id, seedMin+int64(i))
	}

	close(source.release)
	select {
	case err := <-rebuildErr:
		if err != nil {
			t.Fatalf("rebuild: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("rebuild did not finish")
	}

	// After the atomic cutover, the rebuilt generation contains both the
	// source snapshot and every write that crossed the rebuild window.
	serving := coordinator.Alias()
	for i := 0; i < seedCount; i++ {
		id := fmt.Sprintf("seed-%04d", i)
		exactOrder(t, serving, id, seedMin+int64(i))
	}
	for i := 0; i < liveCount; i++ {
		id := fmt.Sprintf("live-%04d", i)
		exactOrder(t, serving, id, liveMin+int64(i))
	}

	matchAll := bleve.NewSearchRequest(bleve.NewMatchAllQuery())
	matchAll.Size = 0
	countResult, err := serving.Search(matchAll)
	if err != nil {
		t.Fatal(err)
	}
	if countResult.Total != seedCount+liveCount {
		t.Fatalf("total after cutover = %d, want %d", countResult.Total, seedCount+liveCount)
	}

	minID := seedMin
	maxID := liveMin + liveCount - 1
	inclusive := true
	rangeQuery := bleve.NewIntegerRangeInclusiveQuery(&minID, &maxID, &inclusive, &inclusive)
	rangeQuery.SetField(testOrderField)
	rangeRequest := bleve.NewSearchRequest(rangeQuery)
	rangeRequest.Size = 0
	rangeResult, err := serving.Search(rangeRequest)
	if err != nil {
		t.Fatal(err)
	}
	if rangeResult.Total != seedCount+liveCount {
		t.Fatalf("range total = %d, want %d", rangeResult.Total, seedCount+liveCount)
	}
}

func TestRebuildRejectsMissingSourceOrFactory(t *testing.T) {
	t.Parallel()

	coordinator := NewCoordinator(mustMemIndex(t))
	if err := coordinator.Rebuild(context.Background(), nil, func() (bleve.Index, error) {
		return mustMemIndex(t), nil
	}); err == nil {
		t.Fatal("expected error for nil source")
	}
	if err := coordinator.Rebuild(context.Background(), &memorySource{}, nil); err == nil {
		t.Fatal("expected error for nil factory")
	}
}

func mustMemIndex(t *testing.T) bleve.Index {
	t.Helper()
	idx, err := bleve.NewMemOnly(testMapping())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = idx.Close() })
	return idx
}
