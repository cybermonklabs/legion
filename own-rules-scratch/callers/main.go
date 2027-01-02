package main

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/types"
	"os"
	"sort"
	"strings"

	"golang.org/x/tools/go/packages"
)

const base = "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

type use struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
	File string `json:"file"`
	Func string `json:"func"`
	Line int    `json:"line"`
	Tags string `json:"tags"`
}

func objID(o types.Object) (string, string) {
	switch o := o.(type) {
	case *types.Func:
		f := o.Origin()
		if r := f.Type().(*types.Signature).Recv(); r != nil {
			t := r.Type()
			if p, ok := t.(*types.Pointer); ok {
				t = p.Elem()
			}
			if n, ok := t.(*types.Named); ok {
				return n.Obj().Name() + "." + f.Name(), "method"
			}
			return "?." + f.Name(), "method"
		}
		return f.Name(), "func"
	case *types.Var:
		v := o.Origin()
		if v.IsField() {
			return v.Name(), "field"
		}
		return v.Name(), "var"
	case *types.TypeName:
		return o.Name(), "type"
	case *types.Const:
		return o.Name(), "const"
	}
	return o.Name(), fmt.Sprintf("%T", o)
}

func main() {
	tags := os.Args[1]
	cfg := &packages.Config{
		Mode:       packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedImports | packages.NeedTypes | packages.NeedSyntax | packages.NeedTypesInfo | packages.NeedExportFile | packages.NeedForTest,
		Tests:      true,
		BuildFlags: []string{"-tags=" + tags, "-buildvcs=false"},
	}
	pkgs, err := packages.Load(cfg, os.Args[2:]...)
	if err != nil {
		panic(err)
	}
	root, _ := os.Getwd()
	seen := map[use]bool{}
	for _, p := range pkgs {
		for _, e := range p.Errors {
			fmt.Fprintln(os.Stderr, p.ID, e)
		}
		if p.PkgPath == base {
			continue
		}
		for _, f := range p.Syntax {
			name := strings.TrimPrefix(p.Fset.Position(f.Pos()).Filename, root+"/")
			for _, d := range f.Decls {
				fn := ""
				if fd, ok := d.(*ast.FuncDecl); ok {
					fn = fd.Name.Name
				}
				ast.Inspect(d, func(n ast.Node) bool {
					id, ok := n.(*ast.Ident)
					if !ok {
						return true
					}
					o := p.TypesInfo.Uses[id]
					if o == nil || o.Pkg() == nil || o.Pkg().Path() != base {
						return true
					}
					n2, k := objID(o)
					if k == "field" {
						return true
					}
					seen[use{n2, k, name, fn, p.Fset.Position(id.Pos()).Line, tags}] = true
					return true
				})
			}
		}
	}
	var out []use
	for u := range seen {
		out = append(out, u)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		if a.File != b.File {
			return a.File < b.File
		}
		return a.Line < b.Line
	})
	json.NewEncoder(os.Stdout).Encode(out)
}
