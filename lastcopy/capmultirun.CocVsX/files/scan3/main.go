package main

import (
	"bufio"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// For each package directory holding a TestMain, report the TestMain's calls (transitively through
// same-package functions and function-valued package variables assigned in the package) that start
// a process: exec.Command, exec.CommandContext, syscall.Exec, unix.Exec, os.StartProcess.
func main() {
	root := os.Args[1]
	list, _ := os.Open(os.Args[2])
	dirs := map[string]bool{}
	sc := bufio.NewScanner(list)
	for sc.Scan() {
		dirs[filepath.Dir(sc.Text())] = true
	}
	var sorted []string
	for d := range dirs {
		sorted = append(sorted, d)
	}
	sort.Strings(sorted)
	for _, dir := range sorted {
		fset := token.NewFileSet()
		pkgs, err := parser.ParseDir(fset, filepath.Join(root, dir), func(fi os.FileInfo) bool { return strings.HasSuffix(fi.Name(), ".go") }, 0)
		if err != nil {
			fmt.Printf("PARSE-ERROR %s: %v\n", dir, err)
			continue
		}
		for _, pkg := range pkgs {
			funcs := map[string]*ast.FuncDecl{}
			assigned := map[string][]string{} // var name -> function names assigned to it
			for _, f := range pkg.Files {
				for _, d := range f.Decls {
					if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Body != nil {
						funcs[fn.Name.Name] = fn
					}
				}
				ast.Inspect(f, func(n ast.Node) bool {
					if as, ok := n.(*ast.AssignStmt); ok && len(as.Lhs) == len(as.Rhs) {
						for i, l := range as.Lhs {
							li, ok1 := l.(*ast.Ident)
							ri, ok2 := as.Rhs[i].(*ast.Ident)
							if ok1 && ok2 {
								assigned[li.Name] = append(assigned[li.Name], ri.Name)
							}
						}
					}
					return true
				})
			}
			tm, ok := funcs["TestMain"]
			if !ok {
				continue
			}
			seen := map[string]bool{}
			var hits []string
			var visit func(name string, body *ast.BlockStmt, path string)
			visit = func(name string, body *ast.BlockStmt, path string) {
				if seen[name] {
					return
				}
				seen[name] = true
				ast.Inspect(body, func(n ast.Node) bool {
					if _, ok := n.(*ast.FuncLit); ok {
						return true
					}
					call, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					switch fun := call.Fun.(type) {
					case *ast.SelectorExpr:
						if x, ok := fun.X.(*ast.Ident); ok {
							s := x.Name + "." + fun.Sel.Name
							switch s {
							case "exec.Command", "exec.CommandContext", "syscall.Exec", "unix.Exec", "os.StartProcess", "syscall.ForkExec":
								hits = append(hits, fmt.Sprintf("%s via %s @%s", s, path, fset.Position(call.Pos())))
							}
						}
					case *ast.Ident:
						if fn, ok := funcs[fun.Name]; ok {
							visit(fun.Name, fn.Body, path+">"+fun.Name)
						}
						for _, target := range assigned[fun.Name] {
							if fn, ok := funcs[target]; ok {
								visit(target, fn.Body, path+">"+fun.Name+"="+target)
							}
						}
					}
					return true
				})
			}
			visit("TestMain", tm.Body, "TestMain")
			if len(hits) > 0 {
				fmt.Printf("EXEC %s (%s)\n", dir, pkg.Name)
				for _, h := range hits {
					fmt.Printf("    %s\n", h)
				}
			}
		}
	}
}
