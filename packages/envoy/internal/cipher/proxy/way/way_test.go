// packages/envoy/internal/cipher/proxy/way/way_test.go
//
// The table's readers, on tables the tests build of stub rows: the lookup from a type to its way,
// the names in table order, the reads by name, the plain row, and the row that fills a slot.
package way_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/proxy/way"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
)

// stubCode is a row's code that puts nothing in.
type stubCode struct{}

func (stubCode) Claims(c *way.Call) (string, bool)                         { return c.Slot, false }
func (stubCode) Admit(*way.Call) *way.Refusal                              { return nil }
func (stubCode) Inject(context.Context, *way.Call) (way.Out, *way.Refusal) { return way.Out{}, nil }

// fillerCode is a row's code that fills every slot with prefix, and counts the drops of each name.
type fillerCode struct {
	stubCode
	prefix string
	drops  map[string]int
}

func (f *fillerCode) Fills(slot string) bool { return strings.HasPrefix(slot, f.prefix) }
func (f *fillerCode) Fill(context.Context, *way.Call) (string, error) {
	return "filled", nil
}
func (f *fillerCode) Drop(name string) { f.drops[name]++ }

// threeRows is the table the lookup is tested on: a and c take a stored value, b the type t.
func threeRows() way.Table {
	return way.Table{
		{Name: "a", Types: []string{""}, Code: stubCode{}},
		{Name: "b", Types: []string{"t"}, Code: stubCode{}},
		{Name: "c", Types: []string{""}, Code: stubCode{}},
	}
}

// TestOfTakesTheFirstRowOfTheTypeItsKindHolds: the lookup is the rows' Types read in table order,
// the first row that takes the type and that the kind holds answering, else the first row that
// takes it, unheld.
func TestOfTakesTheFirstRowOfTheTypeItsKindHolds(t *testing.T) {
	table := threeRows()
	for _, row := range []struct {
		name       string
		ways       []string
		secretType string
		want       string
		held       bool
	}{
		{"a kind holding a and c, a stored value", []string{"a", "c"}, "", "a", true},
		{"a kind holding c alone, a stored value", []string{"c"}, "", "c", true},
		{"a kind holding b alone, a stored value", []string{"b"}, "", "a", false},
		{"a kind holding a alone, the type t", []string{"a"}, "t", "b", false},
		{"a kind holding every row, a type no row takes", []string{"a", "b", "c"}, "u", "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, held := table.Of(proxyrules.Kind{Ways: row.ways}, row.secretType)
			if got != row.want || held != row.held {
				t.Errorf("Of(%v, %q) = %q, %v; want %q, %v", row.ways, row.secretType, got, held, row.want, row.held)
			}
		})
	}
}

// TestNamesAreTheRowsInTableOrder: the names a profiles file is validated against are the rows'
// own, in the order the table holds them.
func TestNamesAreTheRowsInTableOrder(t *testing.T) {
	if got, want := threeRows().Names(), []string{"a", "b", "c"}; !slices.Equal(got, want) {
		t.Errorf("Names() = %v; want %v", got, want)
	}
}

// TestRowAndMintedOnlyAnswerByName: each read by name answers the row of that name, and a name no
// row has answers no row and is not minted-only.
func TestRowAndMintedOnlyAnswerByName(t *testing.T) {
	table := way.Table{
		{Name: "held", Code: stubCode{}, MintedOnly: true},
		{Name: "stored", Code: stubCode{}},
	}
	if !table.MintedOnly("held") {
		t.Error(`MintedOnly("held") = false; want true for the row marked MintedOnly`)
	}
	if table.MintedOnly("stored") {
		t.Error(`MintedOnly("stored") = true; want false for a row not marked`)
	}
	if table.MintedOnly("sniff") {
		t.Error(`MintedOnly("sniff") = true; want false for a name no row has`)
	}
	if row, ok := table.Row("stored"); !ok || row.Name != "stored" {
		t.Errorf(`Row("stored") = %+v, %v; want the row named stored`, row, ok)
	}
	if row, ok := table.Row("sniff"); ok {
		t.Errorf(`Row("sniff") = %+v, true; want no row`, row)
	}
}

// TestPlainIsTheSwapRow: the row every other way is read as under NoKind is the one named
// proxyrules.WaySwap, and a table without one answers the zero row.
func TestPlainIsTheSwapRow(t *testing.T) {
	table := way.Table{{Name: "a", Code: stubCode{}}, {Name: proxyrules.WaySwap, Types: []string{""}, Code: stubCode{}}}
	if got := table.Plain(); got.Name != proxyrules.WaySwap {
		t.Errorf("Plain() = %+v; want the row named %s", got, proxyrules.WaySwap)
	}
	if got := threeRows().Plain(); got.Name != "" || got.Code != nil {
		t.Errorf("Plain() of a table with no swap row = %+v; want the zero row", got)
	}
}

// TestFillerAndDropReachTheRowThatFills: the slot a row's code claims is filled by that code and no
// other slot is, and a drop of a name reaches that code once.
func TestFillerAndDropReachTheRowThatFills(t *testing.T) {
	filler := &fillerCode{prefix: "p:", drops: map[string]int{}}
	table := way.Table{{Name: "plain", Code: stubCode{}}, {Name: "fills", Code: filler}}
	got, ok := table.Filler("p:x")
	if !ok || got != filler {
		t.Errorf(`Filler("p:x") = %v, %v; want the code of the row that fills p:`, got, ok)
	}
	if got, ok := table.Filler("value"); ok {
		t.Errorf(`Filler("value") = %v, true; want no row`, got)
	}
	table.Drop("N")
	if filler.drops["N"] != 1 || len(filler.drops) != 1 {
		t.Errorf("Drop(N) reached the filling code as %v; want N once", filler.drops)
	}
}
