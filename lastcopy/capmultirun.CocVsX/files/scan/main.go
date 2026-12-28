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

func main() {
	root := os.Args[1]
	list, err := os.Open(os.Args[2])
	if err != nil {
		panic(err)
	}
	sc := bufio.NewScanner(list)
	fset := token.NewFileSet()
	seen := 0
	for sc.Scan() {
		rel := sc.Text()
		f, err := parser.ParseFile(fset, filepath.Join(root, rel), nil, 0)
		if err != nil {
			fmt.Printf("PARSE-ERROR %s: %v\n", rel, err)
			continue
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Name.Name != "TestMain" || fn.Recv != nil || fn.Body == nil {
				continue
			}
			params := fn.Type.Params.List
			if len(params) != 1 || len(params[0].Names) != 1 {
				fmt.Printf("ODD-SIGNATURE %s\n", rel)
				continue
			}
			seen++
			m := params[0].Names[0].Name
			var sites []string
			var walk func(n ast.Node, loop int, closure int)
			walk = func(n ast.Node, loop, closure int) {
				ast.Inspect(n, func(x ast.Node) bool {
					switch x := x.(type) {
					case *ast.ForStmt:
						if x.Init != nil {
							walk(x.Init, loop, closure)
						}
						if x.Cond != nil {
							walk(x.Cond, loop, closure)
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
							if id, ok := sel.X.(*ast.Ident); ok && id.Name == m && sel.Sel.Name == "Run" {
								kind = "m.Run"
							}
						}
						if kind == "" {
							for _, a := range x.Args {
								if id, ok := a.(*ast.Ident); ok && id.Name == m {
									kind = "helper:" + exprString(x.Fun)
								}
							}
						}
						if kind != "" {
							sites = append(sites, fmt.Sprintf("%s@%d(loop=%d,closure=%d)", kind, fset.Position(x.Pos()).Line, loop, closure))
						}
					}
					return true
				})
			}
			walk(fn.Body, 0, 0)
			multi := len(sites) > 1
			for _, s := range sites {
				if !strings.Contains(s, "loop=0") || !strings.Contains(s, "closure=0") {
					multi = true
				}
			}
			tag := "single"
			if multi {
				tag = "MULTI"
			}
			if len(sites) == 0 {
				tag = "NONE"
			}
			fmt.Printf("%s %s %s\n", tag, rel, strings.Join(sites, " "))
		}
	}
	fmt.Fprintf(os.Stderr, "TestMain functions: %d\n", seen)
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
