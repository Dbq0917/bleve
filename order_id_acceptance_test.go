package bleve

import (
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/blevesearch/bleve/v2/mapping"
)

const acceptanceOrderCount = 200000

// acceptanceOrderStart is exactly 2^53, the first integer that JavaScript
// Number and float64 JSON decoding cannot represent uniquely.
var acceptanceOrderStart = int64(9007199254740992)

func acceptanceOrderIDs() []int64 {
	ids := make([]int64, acceptanceOrderCount)
	for i := range ids {
		ids[i] = acceptanceOrderStart + int64(i)
	}
	return ids
}

func buildAcceptanceIndex(tb testing.TB, path string, indexMapping mapping.IndexMapping, ids []int64) Index {
	tb.Helper()
	idx, err := New(path, indexMapping)
	if err != nil {
		tb.Fatalf("open acceptance index %s: %v", path, err)
	}

	const batchSize = 1000
	for start := 0; start < len(ids); start += batchSize {
		end := start + batchSize
		if end > len(ids) {
			end = len(ids)
		}
		batch := idx.NewBatch()
		for _, id := range ids[start:end] {
			if err := batch.Index(strconv.FormatInt(id, 10), map[string]any{
				orderIDField: id,
			}); err != nil {
				tb.Fatalf("queue order %d: %v", id, err)
			}
		}
		if err := idx.Batch(batch); err != nil {
			tb.Fatalf("index batch [%d,%d): %v", start, end, err)
		}
	}
	return idx
}

func acceptanceIntegerMapping() mapping.IndexMapping {
	return orderIDTestMapping()
}

func acceptanceLegacyNumericMapping() mapping.IndexMapping {
	indexMapping := NewIndexMapping()
	fieldMapping := NewNumericFieldMapping()
	fieldMapping.Name = orderIDField
	documentMapping := NewDocumentMapping()
	documentMapping.AddFieldMappingsAt(orderIDField, fieldMapping)
	indexMapping.DefaultMapping = documentMapping
	return indexMapping
}

func directorySizeBytes(tb testing.TB, path string) int64 {
	tb.Helper()
	var size int64
	err := filepath.WalkDir(path, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() {
			info, err := entry.Info()
			if err != nil {
				return err
			}
			size += info.Size()
		}
		return nil
	})
	if err != nil {
		tb.Fatalf("measure directory %s: %v", path, err)
	}
	return size
}

func acceptanceSampleIndices(tb testing.TB, count, samples int) []int {
	tb.Helper()
	rng := rand.New(rand.NewSource(20261210))
	permutation := rng.Perm(count)
	return permutation[:samples]
}

func searchAcceptanceExact(tb testing.TB, idx Index, id int64) {
	tb.Helper()
	query := NewIntegerExactQuery(id)
	query.SetField(orderIDField)
	result, err := idx.Search(NewSearchRequestOptions(query, 1, 0, false))
	if err != nil {
		tb.Fatalf("search order %d: %v", id, err)
	}
	if result.Total != 1 || len(result.Hits) != 1 {
		tb.Fatalf("order %d returned total=%d hits=%d", id, result.Total, len(result.Hits))
	}
	if result.Hits[0].ID != strconv.FormatInt(id, 10) {
		tb.Fatalf("order %d returned document %q", id, result.Hits[0].ID)
	}
}

func TestOrderID200kExactLookupAcceptance(t *testing.T) {
	ids := acceptanceOrderIDs()
	indexPath := filepath.Join(t.TempDir(), "integer-order-ids")
	idx := buildAcceptanceIndex(t, indexPath, acceptanceIntegerMapping(), ids)
	t.Cleanup(func() { _ = idx.Close() })

	sampleIndices := acceptanceSampleIndices(t, len(ids), 1000)
	for _, sampleIndex := range sampleIndices[:20] {
		searchAcceptanceExact(t, idx, ids[sampleIndex])
	}

	latencies := make([]time.Duration, len(sampleIndices))
	var totalLatency time.Duration
	for i, sampleIndex := range sampleIndices {
		id := ids[sampleIndex]
		started := time.Now()
		searchAcceptanceExact(t, idx, id)
		latencies[i] = time.Since(started)
		totalLatency += latencies[i]
	}

	sorted := append([]time.Duration(nil), latencies...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	t.Logf("200k corpus, 1000 random exact lookups: total=%s avg=%s p50=%s p99=%s max=%s",
		totalLatency, totalLatency/1000, sorted[499], sorted[990], sorted[999])
	if sorted[999] > 15*time.Millisecond {
		t.Errorf("slowest exact lookup %s exceeds 15ms budget", sorted[999])
	}
}

func TestOrderID200kIndexSizeRatio(t *testing.T) {
	ids := acceptanceOrderIDs()
	root := t.TempDir()

	integerPath := filepath.Join(root, "integer")
	integerIndex := buildAcceptanceIndex(t, integerPath, acceptanceIntegerMapping(), ids)
	if err := integerIndex.Close(); err != nil {
		t.Fatal(err)
	}
	integerSize := directorySizeBytes(t, integerPath)

	legacyPath := filepath.Join(root, "legacy-number")
	legacyIndex := buildAcceptanceIndex(t, legacyPath, acceptanceLegacyNumericMapping(), ids)
	if err := legacyIndex.Close(); err != nil {
		t.Fatal(err)
	}
	legacySize := directorySizeBytes(t, legacyPath)

	ratio := float64(integerSize) / float64(legacySize)
	t.Logf("index size integer=%d bytes legacy-number=%d bytes ratio=%.3f (budget 1.50)",
		integerSize, legacySize, ratio)
	if ratio > 1.5 {
		t.Fatalf("integer index ratio %.3f exceeds 1.5x budget", ratio)
	}
}

func TestOrderID200kRandomRanges(t *testing.T) {
	ids := acceptanceOrderIDs()
	indexPath := filepath.Join(t.TempDir(), "integer-ranges")
	idx := buildAcceptanceIndex(t, indexPath, acceptanceIntegerMapping(), ids)
	t.Cleanup(func() { _ = idx.Close() })

	countOnly := func(min, max int64) uint64 {
		t.Helper()
		inclusive := true
		q := NewIntegerRangeInclusiveQuery(&min, &max, &inclusive, &inclusive)
		q.SetField(orderIDField)
		req := NewSearchRequest(q)
		req.Size = 0
		result, err := idx.Search(req)
		if err != nil {
			t.Fatalf("count range [%d,%d]: %v", min, max, err)
		}
		return result.Total
	}

	broadRanges := []struct {
		minIndex, maxIndex int
	}{
		{0, len(ids) - 1},
		{0, 99999},
		{100000, len(ids) - 1},
		{0, 199},
		{199999, 199999},
		{0, 50000},
		{150000, 199999},
	}
	for _, r := range broadRanges {
		minID, maxID := ids[r.minIndex], ids[r.maxIndex]
		want := uint64(r.maxIndex - r.minIndex + 1)
		if got := countOnly(minID, maxID); got != want {
			t.Fatalf("broad range indices [%d,%d] ids [%d,%d] count=%d want %d",
				r.minIndex, r.maxIndex, minID, maxID, got, want)
		}
	}

	rng := rand.New(rand.NewSource(20261211))
	for trial := 0; trial < 200; trial++ {
		left := rng.Intn(len(ids) - 1000)
		width := rng.Intn(500) + 1
		right := left + width - 1
		if right >= len(ids) {
			right = len(ids) - 1
			left = right - width + 1
		}
		minID, maxID := ids[left], ids[right]
		wantCount := right - left + 1
		if got := countOnly(minID, maxID); got != uint64(wantCount) {
			t.Fatalf("random trial %d range [%d,%d] count=%d want %d",
				trial, minID, maxID, got, wantCount)
		}

		inclusive := true
		q := NewIntegerRangeInclusiveQuery(&minID, &maxID, &inclusive, &inclusive)
		q.SetField(orderIDField)
		req := NewSearchRequestOptions(q, wantCount+10, 0, false)
		req.SortBy([]string{"_id"})
		result, err := idx.Search(req)
		if err != nil {
			t.Fatalf("collect range trial %d: %v", trial, err)
		}
		if len(result.Hits) != wantCount {
			t.Fatalf("random trial %d collected %d hits, want %d", trial, len(result.Hits), wantCount)
		}
		for offset, hit := range result.Hits {
			wantID := strconv.FormatInt(ids[left+offset], 10)
			if hit.ID != wantID {
				t.Fatalf("random trial %d offset %d: hit=%s want=%s", trial, offset, hit.ID, wantID)
			}
		}
	}
}

func BenchmarkOrderIDIntegerExact200k(b *testing.B) {
	ids := acceptanceOrderIDs()
	indexPath := filepath.Join(b.TempDir(), "bench-integer-order-ids")
	idx := buildAcceptanceIndex(b, indexPath, acceptanceIntegerMapping(), ids)
	defer func() { _ = idx.Close() }()

	sampleIndices := acceptanceSampleIndices(b, len(ids), 1000)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		id := ids[sampleIndices[i%len(sampleIndices)]]
		query := NewIntegerExactQuery(id)
		query.SetField(orderIDField)
		result, err := idx.Search(NewSearchRequestOptions(query, 1, 0, false))
		if err != nil {
			b.Fatal(err)
		}
		if result.Total != 1 || len(result.Hits) != 1 || result.Hits[0].ID != strconv.FormatInt(id, 10) {
			b.Fatalf("unexpected result for %d: total=%d hits=%+v", id, result.Total, result.Hits)
		}
	}
}
