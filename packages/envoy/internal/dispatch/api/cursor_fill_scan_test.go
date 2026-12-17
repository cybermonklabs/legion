package api

import (
	"fmt"
	"go/ast"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// cursorFillTables are the progress tables of the boot fills this release declares on store's
// CursorFill: priority_members_fill (store.PriorityMembersFill), priority_members_fields_fill
// (store.PriorityMembersFieldsFill), priority_members_order_fill (store.PriorityMembersOrderFill)
// and issue_resolved_fill (store.IssueResolvedFill). The guards that admit CursorFill.batch's update
// of a progress row whose table it names at run time admit it for these fills alone:
// the item-writer census (cursorFillException in item_writer_census_test.go) and the
// projection walk (runtimeTableSites in projection_walk_test.go) each call
// requireEveryCursorFillDeclared, which fails a CursorFill on any other table until that table is
// named here, with its progress row and the tables its recompute and last statements write shown
// to be no item row and no projected table in the two guards' words.
var cursorFillTables = []string{"priority_members_fill", "priority_members_fields_fill", "priority_members_order_fill", "issue_resolved_fill"}

// requireEveryCursorFillDeclared holds every CursorFill the store package's non-test sources
// declare to a table cursorFillTables names, and every table of that list to a fill that declares
// it, so the list cannot keep a fill nothing declares any longer. It reads the files of
// internal/dispatch/store among the module's parsed sources (moduleSources), the one package
// CursorFill is declared in, so the one a fill on it can be declared in.
//
// A fill is a composite literal of the type, and the check reads the literal's own `table` field,
// which must be a string literal: a literal written as CursorFill{…} or &CursorFill{…}, and one
// whose type is left out as the element of an array or slice literal, or the key or value of a map
// literal, whose element type is CursorFill or *CursorFill (`[]CursorFill{{…}}`,
// `map[string]CursorFill{"k": {…}}`), at any depth of such literals. It reads no later assignment
// to the field (`fill.table = …`), and no literal of a named type defined over CursorFill.
func requireEveryCursorFillDeclared(t *testing.T) {
	t.Helper()
	storeDir := filepath.Join(moduleRoot, "internal", "dispatch", "store")
	declared := map[string]bool{}
	var undeclared []string
	files := 0
	for _, source := range moduleSources(t) {
		if filepath.Dir(source.path) != storeDir {
			continue
		}
		files++
		ast.Inspect(source.file, func(node ast.Node) bool {
			literal, ok := node.(*ast.CompositeLit)
			if !ok || literal.Type == nil {
				return true
			}
			for _, fill := range cursorFillLiterals(literal, literal.Type) {
				at := source.positions.Position(fill.Pos())
				table, spelled := cursorFillTable(fill)
				switch {
				case !spelled:
					undeclared = append(undeclared, fmt.Sprintf("%s:%d: a CursorFill whose table is no string literal", at.Filename, at.Line))
				case !slices.Contains(cursorFillTables, table):
					undeclared = append(undeclared, fmt.Sprintf("%s:%d: a CursorFill on table %q", at.Filename, at.Line, table))
				default:
					declared[table] = true
				}
			}
			return true
		})
	}
	if files == 0 {
		t.Fatalf("the module's sources hold no file of %s, so the scan reads the wrong directory", storeDir)
	}
	if len(undeclared) > 0 {
		t.Errorf("a boot fill on store's CursorFill writes a progress table cursorFillTables does not declare:\n\t%s\n"+
			"CursorFill.batch updates its fill's progress row by a table it names at run time, which no scan "+
			"reads, so the guards admit it for the fills cursorFillTables declares alone. Name the table "+
			"there once its progress row and the tables its recompute and last statements write are shown "+
			"to be no item row (cursorFillException) and no projected table (runtimeTableSites).", strings.Join(undeclared, "\n\t"))
	}
	for _, table := range cursorFillTables {
		if !declared[table] {
			t.Errorf("cursorFillTables names %s, and no CursorFill of %s declares it: take it out of the list, or the scan reads the wrong directory",
				table, storeDir)
		}
	}
}

// cursorFillLiterals are the CursorFill literals of literal, whose type is typ: literal itself
// where typ is CursorFill or *CursorFill, and each literal with its type left out among its
// elements, keys and values, read the same way at the array, slice or map type that gives it its
// type. A literal that spells its own type is no element read here: the scan reaches it itself.
func cursorFillLiterals(literal *ast.CompositeLit, typ ast.Expr) []*ast.CompositeLit {
	if namesCursorFill(typ) {
		return []*ast.CompositeLit{literal}
	}
	var fills []*ast.CompositeLit
	elided := func(element, elementType ast.Expr) {
		if inner, ok := element.(*ast.CompositeLit); ok && inner.Type == nil {
			fills = append(fills, cursorFillLiterals(inner, elementType)...)
		}
	}
	for _, element := range literal.Elts {
		pair, keyed := element.(*ast.KeyValueExpr)
		switch typ := typ.(type) {
		case *ast.ArrayType:
			if keyed {
				element = pair.Value
			}
			elided(element, typ.Elt)
		case *ast.MapType:
			if keyed {
				elided(pair.Key, typ.Key)
				elided(pair.Value, typ.Value)
			}
		}
	}
	return fills
}

// namesCursorFill reports whether typ is CursorFill or *CursorFill.
func namesCursorFill(typ ast.Expr) bool {
	if pointer, ok := typ.(*ast.StarExpr); ok {
		typ = pointer.X
	}
	name, ok := typ.(*ast.Ident)
	return ok && name.Name == "CursorFill"
}

// cursorFillTable is the table a CursorFill literal names in its `table` field, and false where
// the field is missing or no string literal.
func cursorFillTable(literal *ast.CompositeLit) (string, bool) {
	for _, element := range literal.Elts {
		field, ok := element.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if key, ok := field.Key.(*ast.Ident); !ok || key.Name != "table" {
			continue
		}
		value, ok := field.Value.(*ast.BasicLit)
		if !ok || value.Kind != token.STRING {
			return "", false
		}
		table, err := strconv.Unquote(value.Value)
		return table, err == nil
	}
	return "", false
}
