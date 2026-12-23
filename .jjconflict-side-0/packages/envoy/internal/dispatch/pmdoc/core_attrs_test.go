package pmdoc

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestATableCellsColspanHasOneTypeInEveryTree(t *testing.T) {
	t.Parallel()
	parsed, decoded := parsedAndDecodedTable(t)
	a := cellColspan(t, firstTableCell(parsed))
	b := cellColspan(t, firstTableCell(decoded))
	if reflect.TypeOf(a) != reflect.TypeOf(b) {
		t.Errorf("colspan types: parsed %T, decoded %T; want the same Go type", a, b)
	}
	if number := reflect.TypeFor[float64](); !reflect.TypeOf(a).ConvertibleTo(number) || !reflect.TypeOf(b).ConvertibleTo(number) ||
		reflect.ValueOf(a).Convert(number).Float() != 1 || reflect.ValueOf(b).Convert(number).Float() != 1 {
		t.Errorf("colspan values: parsed %v, decoded %v; want 1 in both trees", a, b)
	}
}

func TestTheParsedAndTheDecodedTableTreesAreEqual(t *testing.T) {
	t.Parallel()
	parsed, decoded := parsedAndDecodedTable(t)
	if !parsed.Equal(decoded) {
		t.Error("Equal: parsed and decoded table trees differ")
	}
	if !parsed.EqualWithBlockIDs(decoded) {
		t.Error("EqualWithBlockIDs: parsed and decoded table trees differ")
	}
}

func parsedAndDecodedTable(t *testing.T) (*Node, *Node) {
	t.Helper()
	parsed := ReadForDisplay("| a | b |\n| - | - |\n| 1 | 2 |\n", DisplayLatest)
	wire, err := json.Marshal(parsed.toDisplayJSON())
	if err != nil {
		t.Fatalf("encode the display tree: %v", err)
	}
	decoded, err := FromJSON(wire)
	if err != nil {
		t.Fatalf("decode the display tree: %v", err)
	}
	fillSchemaDefaults(decoded)
	return parsed, decoded
}

func firstTableCell(node *Node) *Node {
	if node.Type == "table_cell" {
		return node
	}
	for _, child := range node.Children {
		if cell := firstTableCell(child); cell != nil {
			return cell
		}
	}
	return nil
}

// Only this helper reads the attribute representation so the test can run at both revisions.
func cellColspan(t *testing.T, cell *Node) any {
	t.Helper()
	if cell == nil {
		t.Fatal("the tree has no table_cell")
	}
	attrs := reflect.ValueOf(cell.Attrs)
	switch attrs.Kind() {
	case reflect.Map:
		if value := attrs.MapIndex(reflect.ValueOf("colspan")); value.IsValid() && !value.IsNil() {
			return value.Interface()
		}
	case reflect.Struct:
		core := attrs.FieldByName("Core")
		if core.Kind() == reflect.Interface && !core.IsNil() {
			core = core.Elem()
			for index := range core.NumField() {
				if core.Type().Field(index).Tag.Get("attr") == "colspan" {
					values := core.Field(index).MethodByName("Get").Call(nil)
					if values[1].Bool() {
						return values[0].Interface()
					}
					break
				}
			}
		}
	}
	t.Fatalf("table_cell in attribute shape %v does not hold colspan", attrs.Type())
	return nil
}
