package document

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"

	"github.com/blevesearch/bleve/v2/analysis"
	"github.com/blevesearch/bleve/v2/numeric"
	"github.com/blevesearch/bleve/v2/size"
	index "github.com/blevesearch/bleve_index_api"
)

var reflectStaticSizeIntegerField int

func init() {
	var f IntegerField
	reflectStaticSizeIntegerField = int(reflect.TypeOf(f).Size())
}

// DefaultIntegerIndexingOptions stores the exact decimal value and indexes
// order-preserving prefix-coded integer terms.
const DefaultIntegerIndexingOptions = index.StoreField | index.IndexField | index.DocValues

// IntegerField indexes a signed 64-bit integer without converting it through
// float64. The stored value is the canonical decimal representation, so
// identifiers above 2^53 remain byte-for-byte exact in search results.
type IntegerField struct {
	name              string
	arrayPositions    []uint64
	options           index.FieldIndexingOptions
	decimal           string
	encoded           numeric.PrefixCoded
	numPlainTextBytes uint64
	length            int
	frequencies       index.TokenFrequencies
}

func (n *IntegerField) Size() int {
	var freqSize int
	if n.frequencies != nil {
		freqSize = n.frequencies.Size()
	}
	return reflectStaticSizeIntegerField + size.SizeOfPtr +
		len(n.name) +
		len(n.arrayPositions)*size.SizeOfUint64 +
		len(n.decimal) +
		len(n.encoded) +
		freqSize
}

func (n *IntegerField) Name() string {
	return n.name
}

func (n *IntegerField) ArrayPositions() []uint64 {
	return n.arrayPositions
}

func (n *IntegerField) Options() index.FieldIndexingOptions {
	return n.options
}

func (n *IntegerField) EncodedFieldType() byte {
	return 'q'
}

func (n *IntegerField) AnalyzedLength() int {
	return n.length
}

func (n *IntegerField) AnalyzedTokenFrequencies() index.TokenFrequencies {
	return n.frequencies
}

// Value returns the exact decimal bytes stored for the field.
func (n *IntegerField) Value() []byte {
	return []byte(n.decimal)
}

// Decimal returns the canonical decimal value.
func (n *IntegerField) Decimal() string {
	return n.decimal
}

// Integer returns the exact signed 64-bit value.
func (n *IntegerField) Integer() (int64, error) {
	return n.encoded.Int64()
}

func (n *IntegerField) Analyze() {
	tokens := make(analysis.TokenStream, 0)
	tokens = append(tokens, &analysis.Token{
		Start:    0,
		End:      len(n.decimal),
		Term:     []byte(n.decimal),
		Position: 1,
		Type:     analysis.AlphaNumeric,
	})
	tokens = append(tokens, &analysis.Token{
		Start:    0,
		End:      len(n.encoded),
		Term:     n.encoded,
		Position: 1,
		Type:     analysis.Numeric,
	})

	original, err := n.encoded.Int64()
	if err == nil {
		shift := DefaultPrecisionStep
		for shift < 64 {
			shiftEncoded, err := numeric.NewPrefixCodedInt64(original, shift)
			if err != nil {
				break
			}
			tokens = append(tokens, &analysis.Token{
				Start:    0,
				End:      len(shiftEncoded),
				Term:     shiftEncoded,
				Position: 1,
				Type:     analysis.Numeric,
			})
			shift += DefaultPrecisionStep
		}
	}

	n.length = len(tokens)
	n.frequencies = analysis.TokenFrequency(tokens, n.arrayPositions, n.options)
}

func (n *IntegerField) GoString() string {
	return fmt.Sprintf("&document.IntegerField{Name:%s, Options: %s, Value: %s}",
		n.name, n.options, n.decimal)
}

func (n *IntegerField) NumPlainTextBytes() uint64 {
	return n.numPlainTextBytes
}

// NewIntegerField creates an exact integer field.
func NewIntegerField(name string, arrayPositions []uint64, value int64) *IntegerField {
	return NewIntegerFieldWithIndexingOptions(name, arrayPositions, value,
		DefaultIntegerIndexingOptions)
}

// NewIntegerFieldWithIndexingOptions creates an exact integer field with
// custom indexing options.
func NewIntegerFieldWithIndexingOptions(name string, arrayPositions []uint64,
	value int64, options index.FieldIndexingOptions) *IntegerField {
	encoded := numeric.MustNewPrefixCodedInt64(value, 0)
	decimal := strconv.FormatInt(value, 10)
	return &IntegerField{
		name:              name,
		arrayPositions:    arrayPositions,
		options:           options,
		decimal:           decimal,
		encoded:           encoded,
		numPlainTextBytes: uint64(len(decimal)),
	}
}

// NewIntegerFieldFromDecimal creates an exact integer field from a decimal
// string. It accepts the canonical representation produced by JSON numbers
// decoded with UseNumber and ordinary decimal identifier strings.
func NewIntegerFieldFromDecimal(name string, arrayPositions []uint64,
	decimal string, options index.FieldIndexingOptions) (*IntegerField, error) {
	normalized := strings.TrimSpace(decimal)
	value, err := strconv.ParseInt(normalized, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("integer field %q has invalid decimal value %q: %w",
			name, decimal, err)
	}
	field := NewIntegerFieldWithIndexingOptions(name, arrayPositions, value, options)
	field.decimal = strconv.FormatInt(value, 10)
	field.numPlainTextBytes = uint64(len(field.decimal))
	return field, nil
}

// NewIntegerFieldFromBytes reconstructs an integer field from its stored
// decimal representation.
func NewIntegerFieldFromBytes(name string, arrayPositions []uint64, value []byte) *IntegerField {
	decimal := string(value)
	field, err := NewIntegerFieldFromDecimal(name, arrayPositions, decimal,
		DefaultIntegerIndexingOptions)
	if err != nil {
		// Stored values were written by this field type and are always valid.
		// Keep the stored bytes visible rather than dropping the field.
		return &IntegerField{
			name:              name,
			arrayPositions:    arrayPositions,
			options:           DefaultIntegerIndexingOptions,
			decimal:           decimal,
			encoded:           numeric.MustNewPrefixCodedInt64(0, 0),
			numPlainTextBytes: uint64(len(value)),
		}
	}
	return field
}
