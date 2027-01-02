package main

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/types"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type decl struct {
	File string   `json:"file"`
	Name string   `json:"name"`
	Test bool     `json:"test"`
	From int      `json:"from"`
	To   int      `json:"to"`
	Uses []string `json:"uses"` // direct, test declarations and production declarations
	Kind string   `json:"kind"`
	Ext  []string `json:"ext"`
}

func objID(o types.Object) string {
	if f, ok := o.(*types.Func); ok {
		f = f.Origin()
		if r := f.Type().(*types.Signature).Recv(); r != nil {
			t := r.Type()
			if p, ok := t.(*types.Pointer); ok {
				t = p.Elem()
			}
			if n, ok := t.(*types.Named); ok {
				return n.Obj().Name() + "." + f.Name()
			}
			return "?." + f.Name()
		}
	}
	return o.Name()
}

func main() {
	w := load(os.Args[2], os.Args[3], strings.Split(os.Args[4], ","))
	for i, e := range w.errs {
		if i < 40 {
			fmt.Fprintln(os.Stderr, e)
		}
	}
	fmt.Fprintln(os.Stderr, len(w.errs), "errors")
	if os.Args[1] == "check" {
		if len(w.errs) > 0 {
			os.Exit(1)
		}
		return
	}
	switch os.Args[1] {
	case "uses":
		uses(w)
	case "rewrite":
		want, wrappers := map[string]bool{}, map[string]string{}
		b, err := os.ReadFile(os.Args[5])
		if err != nil {
			panic(err)
		}
		for _, l := range strings.Fields(string(b)) {
			if from, to, ok := strings.Cut(l, "="); ok {
				wrappers[from] = to
			} else {
				want[l] = true
			}
		}
		rewrite(w, want, wrappers)
	}
}

func uses(w *world) {
	fields := map[types.Object]string{}
	sc := w.pkg.Scope()
	for _, n := range sc.Names() {
		if tn, ok := sc.Lookup(n).(*types.TypeName); ok {
			if st, ok := tn.Type().Underlying().(*types.Struct); ok {
				for i := 0; i < st.NumFields(); i++ {
					if _, had := fields[st.Field(i)]; !had {
						fields[st.Field(i)] = n + "#" + st.Field(i).Name()
					}
				}
			}
		}
	}
	var out []*decl
	visit := func(f *ast.File, isTest bool) {
		file := filepath.Base(w.fset.Position(f.Pos()).Filename)
		one := func(n ast.Node, name, kind string) {
			d := &decl{File: file, Name: name, Test: isTest, Kind: kind, From: w.fset.Position(n.Pos()).Line, To: w.fset.Position(n.End()).Line}
			us, ex := map[string]bool{}, map[string]bool{}
			ast.Inspect(n, func(x ast.Node) bool {
				id, ok := x.(*ast.Ident)
				if !ok {
					return true
				}
				o := w.info.Uses[id]
				if o == nil || o.Pkg() == nil {
					return true
				}
				if v, ok := o.(*types.Var); ok {
					o = v.Origin()
				}
				if o.Pkg() == w.extPkg {
					if o.Parent() == w.extPkg.Scope() {
						us[o.Name()] = true
					}
					return true
				}
				if o.Pkg() != w.pkg {
					if strings.Contains(o.Pkg().Path(), ".") {
						ex[o.Pkg().Path()[strings.LastIndex(o.Pkg().Path(), "/")+1:]+"."+objID(o)] = true
					}
					return true
				}
				if fid, ok := fields[o]; ok {
					us[fid] = true
					return true
				}
				if _, ok := o.(*types.Func); ok {
					us[objID(o)] = true
					return true
				}
				if o.Parent() == sc {
					us[o.Name()] = true
				}
				return true
			})
			delete(us, name)
			for u := range us {
				d.Uses = append(d.Uses, u)
			}
			for u := range ex {
				d.Ext = append(d.Ext, u)
			}
			sort.Strings(d.Uses)
			sort.Strings(d.Ext)
			out = append(out, d)
		}
		for _, dd := range f.Decls {
			switch d := dd.(type) {
			case *ast.FuncDecl:
				o := w.info.Defs[d.Name]
				name := d.Name.Name
				if o != nil {
					name = objID(o)
				}
				if name == "init" {
					name = "init@" + file
				}
				one(d, name, "func")
			case *ast.GenDecl:
				for _, s := range d.Specs {
					switch s := s.(type) {
					case *ast.TypeSpec:
						one(s, s.Name.Name, "type")
					case *ast.ValueSpec:
						for _, n := range s.Names {
							one(s, n.Name, d.Tok.String())
						}
					}
				}
			}
		}
	}
	for _, f := range w.prod {
		visit(f, false)
	}
	for _, f := range append(w.tests, w.ext...) {
		visit(f, true)
	}
	json.NewEncoder(os.Stdout).Encode(out)
}
