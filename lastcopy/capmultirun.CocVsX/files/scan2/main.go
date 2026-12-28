package main

import (
	"bufio"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
)

// For every function that takes a *testing.M or a func() int, print each call that can run the
// suite: m.Run, a call passing m, or a call of a func-typed parameter. Loop and closure depth say
// whether one call site can run more than once.
func main() {
	root := os.Args[1]
	list, err := os.Open(os.Args[2])
	if err != nil {
		panic(err)
	}
	sc := bufio.NewScanner(list)
	fset := token.NewFileSet()
	funcs := 0
	for sc.Scan() {
		rel := sc.Text()
		f, err := parser.ParseFile(fset, filepath.Join(root, rel), nil, 0)
		if err != nil {
			fmt.Printf("PARSE-ERROR %s: %v\n", rel, err)
			continue
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			mNames := map[string]bool{}
			runNames := map[string]bool{}
			for _, p := range fn.Type.Params.List {
				for _, n := range p.Names {
					switch t := p.Type.(type) {
					case *ast.StarExpr:
						if sel, ok := t.X.(*ast.SelectorExpr); ok && sel.Sel.Name == "M" {
							mNames[n.Name] = true
						}
					case *ast.FuncType:
						if (t.Params == nil || len(t.Params.List) == 0) && t.Results != nil && len(t.Results.List) == 1 {
							runNames[n.Name] = true
						}
					}
				}
			}
			if len(mNames) == 0 && len(runNames) == 0 {
				continue
			}
			funcs++
			var sites []string
			multi := false
			var walk func(n ast.Node, loop, closure int)
			walk = func(n ast.Node, loop, closure int) {
				ast.Inspect(n, func(x ast.Node) bool {
					switch x := x.(type) {
					case *ast.ForStmt:
						if x.Init != nil {
							walk(x.Init, loop, closure)
						}
						if x.Cond != nil {
							walk(x.Cond, loop+1, closure)
						}
						if x.Post != nil {
							walk(x.Post, loop+1, closure)
						}
						walk(x.Body, loop+1, closure)
						return false
					case *ast.RangeStmt:
						walk(x.X, loop, closure)
						walk(x.Body, loop+1, closure)
						return false
					case *ast.FuncLit:
						walk(x.Body, loop, closure+1)
						return false
					case *ast.CallExpr:
						kind := ""
						if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
							if id, ok := sel.X.(*ast.Ident); ok && mNames[id.Name] && sel.Sel.Name == "Run" {
								kind = "m.Run"
							}
						}
						if id, ok := x.Fun.(*ast.Ident); ok && runNames[id.Name] {
							kind = "call:" + id.Name
						}
						if kind == "" {
							for _, a := range x.Args {
								if id, ok := a.(*ast.Ident); ok && (mNames[id.Name] || runNames[id.Name]) {
									kind = "pass:" + exprString(x.Fun)
								}
							}
						}
						if kind != "" {
							if loop > 0 {
								multi = true
							}
							sites = append(sites, fmt.Sprintf("%s@%d(loop=%d,closure=%d)", kind, fset.Position(x.Pos()).Line, loop, closure))
						}
					}
					return true
				})
			}
			walk(fn.Body, 0, 0)
			tag := "one"
			switch {
			case len(sites) == 0:
				tag = "NONE"
			case multi:
				tag = "LOOP"
			case len(sites) > 1:
				tag = "SITES"
			}
			fmt.Printf("%s %s:%s %s\n", tag, rel, fn.Name.Name, strings.Join(sites, " "))
		}
	}
	fmt.Fprintf(os.Stderr, "functions: %d\n", funcs)
}

func exprString(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return exprString(e.X) + "." + e.Sel.Name
	default:
		return fmt.Sprintf("%T", e)
	}
}
