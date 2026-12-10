package searcher

import (
	"bytes"
	"context"
	"math"
	"sort"

	"github.com/blevesearch/bleve/v2/numeric"
	"github.com/blevesearch/bleve/v2/search"
	index "github.com/blevesearch/bleve_index_api"
)

// NewIntegerRangeSearcher evaluates a range over exact signed 64-bit integer
// terms. The bounds are used directly in the prefix-coded integer coordinate,
// so values above 2^53 are not rounded through float64.
func NewIntegerRangeSearcher(ctx context.Context, indexReader index.IndexReader,
	min, max *int64, inclusiveMin, inclusiveMax *bool, field string,
	boost float64, options search.SearcherOptions) (search.Searcher, error) {
	minInt64 := int64(math.MinInt64)
	if min != nil {
		minInt64 = *min
	}
	maxInt64 := int64(math.MaxInt64)
	if max != nil {
		maxInt64 = *max
	}

	defaultInclusiveMin := true
	if inclusiveMin == nil {
		inclusiveMin = &defaultInclusiveMin
	}
	defaultInclusiveMax := false
	if inclusiveMax == nil {
		inclusiveMax = &defaultInclusiveMax
	}

	if !*inclusiveMin && minInt64 != math.MaxInt64 {
		minInt64++
	}
	if !*inclusiveMax && maxInt64 != math.MinInt64 {
		maxInt64--
	}

	return newIntegerPrefixRangeSearcher(ctx, indexReader, minInt64, maxInt64,
		field, boost, options)
}

func newIntegerPrefixRangeSearcher(ctx context.Context, indexReader index.IndexReader,
	minInt64, maxInt64 int64, field string, boost float64,
	options search.SearcherOptions) (search.Searcher, error) {
	var fieldDict index.FieldDictContains
	var dictBytesRead uint64
	var isIndexed filterFunc
	var err error
	if irr, ok := indexReader.(index.IndexReaderContains); ok {
		fieldDict, err = irr.FieldDictContains(field)
		if err != nil {
			return nil, err
		}

		isIndexed = func(term []byte) bool {
			found, err := fieldDict.Contains(term)
			return err == nil && found
		}

		dictBytesRead = fieldDict.BytesRead()
	}

	termRanges := splitInt64Range(minInt64, maxInt64, 4)
	var terms [][]byte
	for _, termRange := range termRanges {
		terms = append(terms, enumerateIntegerTermRange(termRange, isIndexed)...)
	}
	if fieldDict != nil {
		if fd, ok := fieldDict.(index.FieldDict); ok {
			if err = fd.Close(); err != nil {
				return nil, err
			}
		}
	}

	if len(terms) < 1 {
		if ctx != nil {
			reportIOStats(ctx, dictBytesRead)
			search.RecordSearchCost(ctx, search.AddM, dictBytesRead)
		}

		// cannot return MatchNoneSearcher because of interaction with
		// commit f391b991c20f02681bacd197afc6d8aed444e132
		return NewMultiTermSearcherBytes(ctx, indexReader, terms, field,
			boost, options, true)
	}

	// for upside_down
	if isIndexed == nil {
		sort.Slice(terms, func(i, j int) bool {
			return bytes.Compare(terms[i], terms[j]) < 0
		})
		terms, err = filterCandidateTerms(indexReader, terms, field)
		if err != nil {
			return nil, err
		}
	}

	if tooManyClauses(len(terms)) {
		return nil, tooManyClausesErr(field, len(terms))
	}

	if ctx != nil {
		reportIOStats(ctx, dictBytesRead)
		search.RecordSearchCost(ctx, search.AddM, dictBytesRead)
	}

	return NewMultiTermSearcherBytes(ctx, indexReader, terms, field,
		boost, options, true)
}

// enumerateIntegerTermRange expands a split prefix range into canonical
// prefix-coded terms at the range's precision. The generic byte-increment
// enumerator is not safe here because prefix-coded payload bytes carry 7 bits
// per byte; incrementing raw bytes can cross chunk boundaries and enumerate
// enormous numbers of invalid terms.
func enumerateIntegerTermRange(termRange *termRange, isIndexed filterFunc) [][]byte {
	if termRange == nil || len(termRange.startTerm) == 0 || len(termRange.endTerm) == 0 {
		return nil
	}

	shift := uint(termRange.startTerm[0] - numeric.ShiftStartInt64)
	start, err := numeric.PrefixCoded(termRange.startTerm).Int64()
	if err != nil {
		return nil
	}
	end, err := numeric.PrefixCoded(termRange.endTerm).Int64()
	if err != nil {
		return nil
	}

	step := uint64(1) << shift
	startUnsigned := uint64(start)
	endUnsigned := uint64(end)
	var rv [][]byte
	for current := startUnsigned; ; current += step {
		term, err := numeric.NewPrefixCodedInt64(int64(current), shift)
		if err == nil && (isIndexed == nil || isIndexed(term)) {
			rv = append(rv, append([]byte(nil), term...))
		}
		if current == endUnsigned {
			break
		}
	}
	return rv
}
