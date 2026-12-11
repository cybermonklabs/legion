package shimwire

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"slices"
	"strings"
	"testing"
)

// A modeled frame must be available to consumers of FrameTypes. Raw is deliberately open-ended.
func TestFrameTypesCoverFrameMethods(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var declared, constants, listed []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		if f.Name.Name != "shimwire" {
			continue
		}
		for _, decl := range f.Decls {
			if group, ok := decl.(*ast.GenDecl); ok && group.Tok == token.CONST {
				for _, spec := range group.Specs {
					for _, name := range spec.(*ast.ValueSpec).Names {
						if strings.HasPrefix(name.Name, "Type") {
							constants = append(constants, name.Name)
						}
					}
				}
			}
			d, ok := decl.(*ast.FuncDecl)
			if !ok || d.Body == nil {
				continue
			}
			if d.Name.Name == "FrameType" && d.Recv != nil {
				if len(d.Recv.List) != 1 {
					t.Fatal("unexpected FrameType receiver")
				}
				recv, ok := d.Recv.List[0].Type.(*ast.Ident)
				if !ok {
					t.Fatal("unexpected FrameType receiver type")
				}
				if recv.Name == "Raw" {
					continue
				}
				if len(d.Body.List) != 1 {
					t.Fatalf("%s.FrameType is not a single return", recv.Name)
				}
				ret, ok := d.Body.List[0].(*ast.ReturnStmt)
				if !ok || len(ret.Results) != 1 {
					t.Fatalf("%s.FrameType is not a single return", recv.Name)
				}
				name, ok := ret.Results[0].(*ast.Ident)
				if !ok {
					t.Fatalf("%s.FrameType does not return a constant", recv.Name)
				}
				declared = append(declared, name.Name)
			}
			if d.Name.Name == "FrameTypes" && d.Recv == nil {
				ast.Inspect(d.Body, func(n ast.Node) bool {
					if lit, ok := n.(*ast.CompositeLit); ok {
						if typ, ok := lit.Type.(*ast.ArrayType); ok {
							if elem, ok := typ.Elt.(*ast.Ident); ok && elem.Name == "string" {
								for _, item := range lit.Elts {
									if name, ok := item.(*ast.Ident); ok {
										listed = append(listed, name.Name)
									} else {
										t.Error("FrameTypes contains a non-constant entry")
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
		t.Fatalf("frame method constants %v; FrameTypes entries %v", declared, listed)
	}
	if len(constants) == 0 || !slices.Equal(slices.Sorted(slices.Values(constants)), slices.Sorted(slices.Values(listed))) {
		t.Fatalf("frame type constants %v; FrameTypes entries %v", constants, listed)
	}
	seen := map[string]bool{}
	for _, frame := range FrameTypes() {
		if frame == "" || seen[frame] {
			t.Errorf("empty or duplicate frame type %q", frame)
		}
		seen[frame] = true
	}
	if len(seen) != len(declared) {
		t.Errorf("FrameTypes returned %d types for %d methods", len(seen), len(declared))
	}
}
