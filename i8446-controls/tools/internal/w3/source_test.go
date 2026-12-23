package w3

import (
	"go/ast"
	"go/parser"
	"go/token"
	"sort"
	"strings"
	"testing"
)

func allLines(src string) map[int]int {
	changes := map[int]int{}
	for n := range strings.Split(src, "\n") {
		changes[n+1] = 1
	}
	return changes
}

func TestItemUnitsPreserveSubrows(t *testing.T) {
	src := `package p
import "testing"
func check(t *testing.T) { t.Fatalf("bad") }
func TestRows(t *testing.T) {
	for _, path := range []struct{name string; header any}{
		{"core", nil}, {"request", []byte("id")},
	} {
		header := weigh(path.header)
		rows := []struct{name string}{{"body"}}
		if header > 0 { rows = append(rows, struct{name string}{"header"}) }
		for _, row := range rows { check(t); _ = row }
	}
	for _, past := range []struct{name string}{{"spent request"}} { _ = past }
}
`
	items, err := ExtractFile("1", "x_test.go", nil, []byte(src), nil, allLines(src), map[string]bool{"check": true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var sub, assertions int
	for _, item := range items {
		if item.Kind == "subrow" {
			sub++
			if strings.Contains(item.Label, "core") {
				t.Fatalf("nil header row expanded: %+v", item)
			}
		}
		if item.Kind == "assert" && strings.Contains(item.Text, "check(t)") {
			assertions++
		}
	}
	if sub != 1 || assertions != 1 {
		t.Fatalf("subrows=%d assertions=%d, want 1 each", sub, assertions)
	}
}

func TestNamedRowTypesAndNestedLoopsExpandSubrows(t *testing.T) {
	src := `package p
import "testing"
func TestNested(t *testing.T) {
	routes := []route{{name: "core"}, {name: "stored", header: []byte("id")}, {name: "raw", header: nil}}
	for _, deadline := range []string{"live", "spent"} {
		for _, r := range routes {
			size := len(r.header)
			if size > 0 {
				cases = append(cases, route{name: deadline + r.name})
			}
		}
	}
}
`
	declared, err := parser.ParseFile(token.NewFileSet(), "route.go", "package p\ntype route struct{ name string; header []byte }\n", 0)
	if err != nil {
		t.Fatal(err)
	}
	spec := declared.Decls[0].(*ast.GenDecl).Specs[0].(*ast.TypeSpec)
	items, err := ExtractFileWith("1", "x_test.go", nil, []byte(src), nil, allLines(src), nil, nil, TypeIndex{"route": spec.Type}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var rows, subrows []string
	for _, item := range items {
		switch item.Kind {
		case "row":
			rows = append(rows, item.Label)
		case "subrow":
			subrows = append(subrows, item.Label+"@"+item.Table)
		}
	}
	sort.Strings(rows)
	sort.Strings(subrows)
	if got := strings.Join(rows, ","); got != "core,live,raw,spent,stored" {
		t.Fatalf("rows = %s, want the named-type table's three and the ranged strings' two", got)
	}
	if got := strings.Join(subrows, ","); got != "core@routes,stored@routes" {
		t.Fatalf("subrows = %s, want routes' elements whose header is not the literal nil", got)
	}
}

func TestExactKeepsStatementOrder(t *testing.T) {
	if !OrderedIn([]string{"one()", "two()", "three()"}, "two()", "one()", "three()") {
		t.Fatal("ordered item not found")
	}
	if OrderedIn([]string{"two()", "one()", "three()"}, "two()", "one()", "three()") {
		t.Fatal("moved item accepted")
	}
	if !OrderedIn([]string{"one()", "two()", "other()", "three()"}, "two()", "one()", "three()") {
		t.Fatal("unrelated insertion rejected")
	}
	if !OrderedIn([]string{"two()", "three()"}, "two()", "gone()", "three()") {
		t.Fatal("a neighbour the head no longer holds constrained the order")
	}
}
