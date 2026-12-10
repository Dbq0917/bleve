# Exact integer identifiers and zero-gap rebuilds

Auto-increment order numbers can exceed JavaScript's `Number.MAX_SAFE_INTEGER`
(`9007199254740991`, or `2^53 - 1`). The legacy `number` mapping stores
values through `float64`; adjacent integers above that boundary can round to
the same value, causing duplicate-looking hits, merged ranges, and changed
digits in responses. Indexing the ID only as keyword text preserves exact
terms but does not provide numeric range filtering.

## Use the `integer` field type

The `integer` mapping keeps signed 64-bit values exact. It emits the same
order-preserving prefix-coded terms as the numeric path for efficient range
searches, while the stored value is the canonical decimal string. Search
`Fields` returns it as `encoding/json.Number`, which marshals as a JSON number
without float64 rounding. The Bleve document ID should also be the decimal
order number so `hit.ID` is always exact.

```go
indexMapping := bleve.NewIndexMapping()
orderIDMapping := bleve.NewIntegerFieldMapping()
orderIDMapping.Name = "order_id"

documentMapping := bleve.NewDocumentMapping()
documentMapping.AddFieldMappingsAt("order_id", orderIDMapping)
indexMapping.DefaultMapping = documentMapping

index, err := bleve.New("/var/lib/order-index", indexMapping)
if err != nil {
    return err
}

orderID := int64(9007199254740993)
err = index.Index(strconv.FormatInt(orderID, 10), map[string]any{
    "order_id": orderID,
})
```

When the HTTP/JSON entry point decodes requests into `map[string]any`, use
`json.Decoder.UseNumber()` or carry the identifier as a decimal string before
calling Bleve. A default `encoding/json` decode into `interface{}` has already
rounded an out-of-safe-range number before Bleve can recover the original
digits.

## Exact and range queries

```go
exact := bleve.NewIntegerExactQuery(9007199254740993)
exact.SetField("order_id")

minID := int64(9007199254740992)
maxID := int64(9007199254741000)
inclusive := true
rangeQuery := bleve.NewIntegerRangeInclusiveQuery(
    &minID, &maxID, &inclusive, &inclusive)
rangeQuery.SetField("order_id")

request := bleve.NewSearchRequestOptions(rangeQuery, 100, 0, false)
request.Fields = []string{"order_id"}
result, err := index.Search(request)
```

The JSON query form is:

```json
{
  "integer_range": {
    "min": 9007199254740992,
    "max": 9007199254741000,
    "inclusive_min": true,
    "inclusive_max": true
  },
  "field": "order_id"
}
```

## Rebuild without a query gap

A full rebuild should not replace the serving alias before the replacement
has caught up and before writes crossing the cutover are accounted for. The
`github.com/blevesearch/bleve/v2/rebuild` package implements a safe protocol:

1. The old index remains the only alias member while the replacement is built.
2. Writes through `rebuild.Coordinator` go to the active old index and are also
   shadow-written to the rebuild index.
3. The source snapshot and incremental changes are replayed into the rebuild.
4. A short coordinator lock applies the final source delta and performs the
   atomic `IndexAlias.Swap`.
5. After the swap, writes route to the rebuilt index.

```go
coordinator := rebuild.NewCoordinator(currentIndex)

err := coordinator.Rebuild(ctx, orderSource, func() (bleve.Index, error) {
    return bleve.New("/var/lib/order-index.rebuild", indexMapping)
})
if err != nil {
    return err
}

// New orders use the coordinator while the service is running.
_ = coordinator.Index(orderIDString, orderDocument)
results, err := coordinator.Search(searchRequest)
```

During the long rebuild, searches through `coordinator.Alias()` continue to
use the old generation and therefore see every accepted write. The atomic
alias switch prevents readers from observing an empty replacement or a
boundary document appearing and disappearing.

The repository tests cover 200,000 identifiers around `2^53`, 1,000 random
exact lookups, randomized inclusive ranges, index-size ratio, and concurrent
writes during a blocked rebuild. On the development machine used for the
implementation, 1,000 random exact lookups had a maximum latency below
0.5 ms and the integer index was about 0.96x the legacy numeric index size.
