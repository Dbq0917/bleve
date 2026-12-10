package query

import (
	"context"
	"fmt"

	"github.com/blevesearch/bleve/v2/mapping"
	"github.com/blevesearch/bleve/v2/search"
	"github.com/blevesearch/bleve/v2/search/searcher"
	index "github.com/blevesearch/bleve_index_api"
)

// IntegerRange is the JSON payload for an exact signed 64-bit integer range.
type IntegerRange struct {
	Min          *int64 `json:"min,omitempty"`
	Max          *int64 `json:"max,omitempty"`
	InclusiveMin *bool  `json:"inclusive_min,omitempty"`
	InclusiveMax *bool  `json:"inclusive_max,omitempty"`
}

// IntegerRangeQuery searches an "integer" field using exact int64 endpoints.
// It is the precision-safe counterpart of NumericRangeQuery for identifiers
// and other integer values larger than 2^53.
type IntegerRangeQuery struct {
	Range    IntegerRange `json:"integer_range"`
	FieldVal string       `json:"field,omitempty"`
	BoostVal *Boost       `json:"boost,omitempty"`
}

// NewIntegerRangeQuery creates a range query where the minimum is inclusive
// and the maximum is exclusive.
func NewIntegerRangeQuery(min, max *int64) *IntegerRangeQuery {
	return NewIntegerRangeInclusiveQuery(min, max, nil, nil)
}

// NewIntegerRangeInclusiveQuery creates an integer range query with explicit
// endpoint inclusion.
func NewIntegerRangeInclusiveQuery(min, max *int64,
	minInclusive, maxInclusive *bool) *IntegerRangeQuery {
	return &IntegerRangeQuery{
		Range: IntegerRange{
			Min:          min,
			Max:          max,
			InclusiveMin: minInclusive,
			InclusiveMax: maxInclusive,
		},
	}
}

// NewIntegerExactQuery creates an exact match for one integer value.
func NewIntegerExactQuery(value int64) *IntegerRangeQuery {
	inclusive := true
	return NewIntegerRangeInclusiveQuery(&value, &value, &inclusive, &inclusive)
}

func (q *IntegerRangeQuery) SetBoost(b float64) {
	boost := Boost(b)
	q.BoostVal = &boost
}

func (q *IntegerRangeQuery) Boost() float64 {
	return q.BoostVal.Value()
}

func (q *IntegerRangeQuery) SetField(f string) {
	q.FieldVal = f
}

func (q *IntegerRangeQuery) Field() string {
	return q.FieldVal
}

func (q *IntegerRangeQuery) Searcher(ctx context.Context, i index.IndexReader,
	m mapping.IndexMapping, options search.SearcherOptions) (search.Searcher, error) {
	field := q.FieldVal
	if q.FieldVal == "" {
		field = m.DefaultSearchField()
	}
	ctx = context.WithValue(ctx, search.QueryTypeKey, search.Numeric)
	return searcher.NewIntegerRangeSearcher(ctx, i, q.Range.Min, q.Range.Max,
		q.Range.InclusiveMin, q.Range.InclusiveMax, field,
		q.BoostVal.Value(), options)
}

func (q *IntegerRangeQuery) Validate() error {
	if q.Range.Min == nil && q.Range.Max == nil {
		return fmt.Errorf("integer range query must specify min or max")
	}
	if q.Range.Min != nil && q.Range.Max != nil && *q.Range.Min > *q.Range.Max {
		return fmt.Errorf("integer range query min must not be greater than max")
	}
	return nil
}
