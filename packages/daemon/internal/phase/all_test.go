package phase

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// A phase added to the workflow must also be available to consumers of All.
func TestAllCoversPhaseDeclarations(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var declared []Phase
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		if f.Name.Name != "phase" {
			continue
		}
		for _, decl := range f.Decls {
			d, ok := decl.(*ast.GenDecl)
			if !ok || d.Tok != token.CONST {
				continue
			}
			phaseType := false
			for _, spec := range d.Specs {
				v := spec.(*ast.ValueSpec)
				if v.Type != nil || len(v.Values) != 0 {
					typ, ok := v.Type.(*ast.Ident)
					phaseType = ok && typ.Name == "Phase"
				}
				if !phaseType {
					continue
				}
				if len(v.Names) != len(v.Values) {
					t.Fatal("phase constants must have explicit values")
				}
				for _, value := range v.Values {
					lit, ok := value.(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						t.Fatal("phase constant is not a string literal")
					}
					text, err := strconv.Unquote(lit.Value)
					if err != nil {
						t.Fatal(err)
					}
					declared = append(declared, Phase(text))
				}
			}
		}
	}
	all := AllValues()
	if len(declared) == 0 || !slices.Equal(slices.Sorted(slices.Values(declared)), slices.Sorted(slices.Values(all))) {
		t.Fatalf("declared phases %v; AllValues %v", declared, all)
	}
	seen := map[Phase]bool{}
	for _, p := range all {
		if p == "" || seen[p] {
			t.Errorf("empty or duplicate phase %q", p)
		}
		seen[p] = true
	}
	first := all[0]
	all[0] = "changed"
	if got := AllValues()[0]; got != first {
		t.Errorf("changing one returned slice changed the phase vocabulary: %q", got)
	}
}
