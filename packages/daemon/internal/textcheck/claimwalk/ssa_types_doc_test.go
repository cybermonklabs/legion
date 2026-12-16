package claimwalk

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
	"golang.org/x/tools/go/packages"
)

// The package doc lists, one item each, how the walk treats every type go/ssa defines that
// implements ssa.Value or ssa.Instruction. The reader and execution leave a value outside their
// cases unread, and execution refuses any other instruction outside them, so a go/ssa update that
// adds a type refuses what it cannot read; this test fails on such a type until the list says how
// the walk treats it, and on an item that names no such type.
func TestSSATypesAreEachAnItemOfThePackageDoc(t *testing.T) {
	t.Parallel()
	// The go command runs in the module's checkout: under Bazel a test's working directory holds
	// links to its declared files alone, so it finds no module there.
	loaded, err := packages.Load(&packages.Config{Mode: packages.NeedTypes | packages.NeedName, Dir: testcheckout.In(t, filepath.Join("..", "..", ".."))}, "golang.org/x/tools/go/ssa")
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded) != 1 || len(loaded[0].Errors) > 0 || loaded[0].Types == nil {
		t.Fatalf("load golang.org/x/tools/go/ssa: %v", loaded)
	}
	scope := loaded[0].Types.Scope()
	var interfaces []*types.Interface
	for _, name := range []string{"Value", "Instruction"} {
		interfaces = append(interfaces, scope.Lookup(name).Type().Underlying().(*types.Interface))
	}
	var defined []string
	for _, name := range scope.Names() {
		object, ok := scope.Lookup(name).(*types.TypeName)
		if !ok || !object.Exported() || object.IsAlias() || types.IsInterface(object.Type()) {
			continue
		}
		for _, iface := range interfaces {
			if types.Implements(object.Type(), iface) || types.Implements(types.NewPointer(object.Type()), iface) {
				defined = append(defined, name)
				break
			}
		}
	}
	if len(defined) == 0 {
		t.Fatal("go/ssa defines no type that implements ssa.Value or ssa.Instruction; the load read no types")
	}
	listed := packageDocItems(t)
	for _, name := range defined {
		if !slices.Contains(listed, name) {
			t.Errorf("the package doc lists no item for go/ssa's %s, which implements ssa.Value or ssa.Instruction", name)
		}
	}
	for _, name := range listed {
		if !slices.Contains(defined, name) {
			t.Errorf("the package doc lists %s, which go/ssa does not define as a type implementing ssa.Value or ssa.Instruction", name)
		}
	}
}

// packageDocItems names each item of the form "- Name: ..." in the comment above package
// claimwalk, the list of go/ssa types; the doc's other lists name qualified functions.
func packageDocItems(t *testing.T) []string {
	t.Helper()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	files := token.NewFileSet()
	var doc *ast.CommentGroup
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(files, name, nil, parser.ParseComments|parser.PackageClauseOnly)
		if err != nil {
			t.Fatal(err)
		}
		if file.Doc == nil {
			continue
		}
		if doc != nil {
			t.Fatalf("%s holds a second package doc", name)
		}
		doc = file.Doc
	}
	if doc == nil {
		t.Fatal("no file of the package holds its doc")
	}
	item := regexp.MustCompile(`^\s*- ([A-Za-z]\w*): `)
	var listed []string
	for line := range strings.SplitSeq(doc.Text(), "\n") {
		if match := item.FindStringSubmatch(line); match != nil {
			listed = append(listed, match[1])
		}
	}
	return listed
}
