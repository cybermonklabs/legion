package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestRequiredSetEvidenceLookupStaysInsideAccessor(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	sources := make(map[string]string)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || filepath.Ext(name) != ".go" || strings.HasSuffix(name, "_test.go") {
			continue
		}
		source, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		sources[name] = string(source)
	}

	const policy = "required_set_audit.go"
	if sources[policy] == "" {
		t.Fatalf("the test could not read %s", policy)
	}
	control := maps.Clone(sources)
	control[policy] += "\nfunc bypassEvidence(e evidence) { e.lookup() }\n"
	_, _, bypasses := evidenceReadSites(t, control)
	if len(bypasses) != 1 || bypasses[0].Filename != policy {
		t.Fatalf("the injected raw lookup must be the one bypass, got %v", bypasses)
	}
	t.Logf("the control found the injected raw lookup at %s", bypasses[0])

	selections, accessorLookups, bypasses := evidenceReadSites(t, sources)
	t.Logf("%d evidence selection call sites, %d raw lookups in the accessor, %d raw lookups outside it", selections, accessorLookups, len(bypasses))
	if selections == 0 || accessorLookups != 1 || len(bypasses) != 0 {
		t.Fatalf("expected evidence selections and exactly one raw lookup, inside the accessor; bypasses: %v", bypasses)
	}
}

func evidenceReadSites(t *testing.T, sources map[string]string) (selections, accessorLookups int, bypasses []token.Position) {
	t.Helper()
	positions := token.NewFileSet()
	for _, name := range slices.Sorted(maps.Keys(sources)) {
		file, err := parser.ParseFile(positions, name, sources[name], parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			accessor := name == "required_set_evidence.go" && isEvidenceReadMethod(decl)
			ast.Inspect(decl, func(node ast.Node) bool {
				switch node := node.(type) {
				case *ast.CallExpr:
					if selector, ok := node.Fun.(*ast.SelectorExpr); ok && strings.HasPrefix(name, "required_set") {
						switch selector.Sel.Name {
						case "field", "items", "keys":
							selections++
						}
					}
				case *ast.SelectorExpr:
					if node.Sel.Name == "lookup" {
						if accessor {
							accessorLookups++
						} else {
							bypasses = append(bypasses, positions.Position(node.Pos()))
						}
					}
				}
				return true
			})
		}
	}
	return selections, accessorLookups, bypasses
}

func isEvidenceReadMethod(decl ast.Decl) bool {
	method, ok := decl.(*ast.FuncDecl)
	if !ok || method.Name.Name != "read" || method.Recv == nil || len(method.Recv.List) != 1 {
		return false
	}
	receiver, ok := method.Recv.List[0].Type.(*ast.Ident)
	return ok && receiver.Name == "evidence"
}
