package bleve

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/blevesearch/bleve/v2/mapping"
	"github.com/blevesearch/bleve/v2/search/query"
)

const orderIDField = "order_id"

func orderIDTestMapping() mapping.IndexMapping {
	im := NewIndexMapping()
	fieldMapping := NewIntegerFieldMapping()
	fieldMapping.Name = orderIDField
	documentMapping := NewDocumentMapping()
	documentMapping.AddFieldMappingsAt(orderIDField, fieldMapping)
	im.DefaultMapping = documentMapping
	return im
}

func openOrderIDIndex(t *testing.T) Index {
	t.Helper()
	indexPath := filepath.Join(t.TempDir(), "order-ids")
	idx, err := New(indexPath, orderIDTestMapping())
	if err != nil {
		t.Fatalf("open index: %v", err)
	}
	t.Cleanup(func() { _ = idx.Close() })
	return idx
}

func indexOrderIDs(t *testing.T, idx Index, ids []int64) {
	t.Helper()
	batch := idx.NewBatch()
	for _, id := range ids {
		if err := batch.Index(strconv.FormatInt(id, 10), map[string]any{
			orderIDField: id,
		}); err != nil {
			t.Fatalf("queue index %d: %v", id, err)
		}
	}
	if err := idx.Batch(batch); err != nil {
		t.Fatalf("batch index: %v", err)
	}
}

func searchOrderIDs(t *testing.T, idx Index, q query.Query, size int) []string {
	t.Helper()
	req := NewSearchRequestOptions(q, size, 0, false)
	req.Fields = []string{orderIDField}
	req.SortBy([]string{"_id"})
	result, err := idx.Search(req)
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	ids := make([]string, 0, len(result.Hits))
	for _, hit := range result.Hits {
		ids = append(ids, hit.ID)
	}
	return ids
}

func TestIntegerOrderIDBoundaryExactAndRange(t *testing.T) {
	t.Parallel()

	const safeIntegerLimit = int64(9007199254740991) // 2^53 - 1
	ids := make([]int64, 0, 80)
	for id := safeIntegerLimit - 31; id <= safeIntegerLimit+48; id++ {
		ids = append(ids, id)
	}

	idx := openOrderIDIndex(t)
	indexOrderIDs(t, idx, ids)

	for _, id := range ids {
		q := NewIntegerExactQuery(id)
		q.SetField(orderIDField)
		req := NewSearchRequestOptions(q, 10, 0, false)
		req.Fields = []string{orderIDField}
		result, err := idx.Search(req)
		if err != nil {
			t.Fatalf("exact query %d: %v", id, err)
		}
		if result.Total != 1 || len(result.Hits) != 1 {
			t.Fatalf("id %d: total=%d hits=%d, want exactly one", id, result.Total, len(result.Hits))
		}
		hit := result.Hits[0]
		if hit.ID != strconv.FormatInt(id, 10) {
			t.Fatalf("id %d returned document ID %q", id, hit.ID)
		}
		gotNumber, ok := hit.Fields[orderIDField].(json.Number)
		if !ok {
			t.Fatalf("id %d field type %T, want json.Number", id, hit.Fields[orderIDField])
		}
		if gotNumber.String() != strconv.FormatInt(id, 10) {
			t.Fatalf("id %d returned field %s", id, gotNumber)
		}

		termQuery := NewTermQuery(strconv.FormatInt(id, 10))
		termQuery.SetField(orderIDField)
		termResult, err := idx.Search(NewSearchRequestOptions(termQuery, 10, 0, false))
		if err != nil {
			t.Fatalf("decimal term query %d: %v", id, err)
		}
		if termResult.Total != 1 || len(termResult.Hits) != 1 ||
			termResult.Hits[0].ID != strconv.FormatInt(id, 10) {
			t.Fatalf("decimal term query %d returned %+v", id, termResult.Hits)
		}

		raw, err := json.Marshal(result)
		if err != nil {
			t.Fatalf("marshal result for %d: %v", id, err)
		}
		wantJSON := fmt.Sprintf(`"order_id":%d`, id)
		if !strings.Contains(string(raw), wantJSON) {
			t.Fatalf("JSON result for %d lacks exact %s in %s", id, wantJSON, raw)
		}
	}

	for _, bounds := range []struct {
		min, max int64
	}{
		{ids[0], ids[len(ids)-1]},
		{safeIntegerLimit - 16, safeIntegerLimit + 16},
		{safeIntegerLimit + 1, safeIntegerLimit + 12},
		{safeIntegerLimit - 12, safeIntegerLimit - 1},
	} {
		minInclusive := true
		maxInclusive := true
		q := NewIntegerRangeInclusiveQuery(&bounds.min, &bounds.max,
			&minInclusive, &maxInclusive)
		q.SetField(orderIDField)

		want := make([]string, 0)
		for _, id := range ids {
			if id >= bounds.min && id <= bounds.max {
				want = append(want, strconv.FormatInt(id, 10))
			}
		}
		sort.Strings(want)
		got := searchOrderIDs(t, idx, q, len(ids)+10)
		if !equalStringSlices(got, want) {
			t.Fatalf("range [%d,%d] got %v want %v", bounds.min, bounds.max, got, want)
		}
	}
}

func TestIntegerRangeQueryJSONPreservesLargeEndpoints(t *testing.T) {
	t.Parallel()

	input := []byte(`{"integer_range":{"min":9007199254740992,"max":9007199254741000,` +
		`"inclusive_min":true,"inclusive_max":true},"field":"order_id"}`)
	q, err := query.ParseQuery(input)
	if err != nil {
		t.Fatalf("parse query: %v", err)
	}
	integerQuery, ok := q.(*query.IntegerRangeQuery)
	if !ok {
		t.Fatalf("query type %T, want *query.IntegerRangeQuery", q)
	}
	if integerQuery.Range.Min == nil || *integerQuery.Range.Min != 9007199254740992 {
		t.Fatalf("min endpoint not exact: %#v", integerQuery.Range.Min)
	}
	if integerQuery.Range.Max == nil || *integerQuery.Range.Max != 9007199254741000 {
		t.Fatalf("max endpoint not exact: %#v", integerQuery.Range.Max)
	}
}

func TestIntegerFieldAcceptsUseNumberJSON(t *testing.T) {
	t.Parallel()

	idx := openOrderIDIndex(t)
	decoder := json.NewDecoder(strings.NewReader(`{"order_id":9007199254740993}`))
	decoder.UseNumber()
	var doc map[string]any
	if err := decoder.Decode(&doc); err != nil {
		t.Fatal(err)
	}
	if err := idx.Index("9007199254740993", doc); err != nil {
		t.Fatal(err)
	}

	q := NewIntegerExactQuery(9007199254740993)
	q.SetField(orderIDField)
	result, err := idx.Search(NewSearchRequestOptions(q, 10, 0, false))
	if err != nil {
		t.Fatal(err)
	}
	if result.Total != 1 || result.Hits[0].ID != "9007199254740993" {
		t.Fatalf("UseNumber document not found exactly: %+v", result.Hits)
	}
}

func equalStringSlices(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}
