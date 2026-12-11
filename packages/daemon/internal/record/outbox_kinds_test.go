package record

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"slices"
	"strings"
	"testing"
)

// A new outbox kind must be available to consumers of OutboxKinds.
func TestOutboxKindsCoverDeclarations(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var declared, listed []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		if f.Name.Name != "record" {
			continue
		}
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.GenDecl:
				if d.Tok != token.CONST {
					continue
				}
				kindType := false
				for _, spec := range d.Specs {
					v := spec.(*ast.ValueSpec)
					if v.Type != nil || len(v.Values) != 0 {
						typ, ok := v.Type.(*ast.Ident)
						kindType = ok && typ.Name == "OutboxKind"
					}
					for _, name := range v.Names {
						if kindType {
							declared = append(declared, name.Name)
						} else if strings.HasPrefix(name.Name, "OutboxKind") {
							t.Errorf("outbox kind %s lacks an explicit OutboxKind type", name.Name)
						}
					}
				}
			case *ast.FuncDecl:
				if d.Name.Name != "OutboxKinds" || d.Body == nil {
					continue
				}
				ast.Inspect(d.Body, func(n ast.Node) bool {
					if lit, ok := n.(*ast.CompositeLit); ok {
						if typ, ok := lit.Type.(*ast.ArrayType); ok {
							if elem, ok := typ.Elt.(*ast.Ident); ok && elem.Name == "OutboxKind" {
								for _, item := range lit.Elts {
									if name, ok := item.(*ast.Ident); ok {
										listed = append(listed, name.Name)
									} else {
										t.Error("OutboxKinds contains a non-constant entry")
									}
								}
							}
						}
					}
					return true
				})
			}
		}
	}
	if len(declared) == 0 || !slices.Equal(slices.Sorted(slices.Values(declared)), slices.Sorted(slices.Values(listed))) {
		t.Fatalf("outbox constants %v; OutboxKinds entries %v", declared, listed)
	}
	seen := map[OutboxKind]bool{}
	for _, kind := range OutboxKinds() {
		if kind == "" || seen[kind] {
			t.Errorf("empty or duplicate outbox kind %q", kind)
		}
		seen[kind] = true
	}
	if len(seen) != len(declared) {
		t.Errorf("OutboxKinds returned %d kinds for %d declarations", len(seen), len(declared))
	}
}
