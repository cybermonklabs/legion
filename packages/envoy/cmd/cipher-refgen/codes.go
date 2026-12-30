package main

import (
	"errors"
	"fmt"
	"go/ast"
	"go/printer"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

func checkHelperRefusals(root string, codes []docConst) error {
	src, err := parseDir(root, helperDir)
	if err != nil {
		return err
	}
	documented := map[string]bool{}
	for _, c := range codes {
		documented[c.name] = true
	}
	var problems []string
	for _, f := range src.files {
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok || len(lit.Elts) == 0 {
				return true
			}
			if t, ok := lit.Type.(*ast.Ident); !ok || t.Name != "Response" {
				return true
			}
			var code ast.Expr
			for _, e := range lit.Elts {
				kv, ok := e.(*ast.KeyValueExpr)
				if !ok {
					problems = append(problems, src.at(lit)+": a helper Response names its fields")
					return true
				}
				key, _ := kv.Key.(*ast.Ident)
				switch {
				case key == nil:
				case key.Name == "OK":
					if v, ok := kv.Value.(*ast.Ident); ok && v.Name == "true" {
						return true
					}
				case key.Name == "Code":
					code = kv.Value
				}
			}
			switch id, _ := code.(*ast.Ident); {
			case code == nil:
				problems = append(problems, src.at(lit)+": a helper refusal sets no Code")
			case id == nil || !documented[id.Name]:
				problems = append(problems, fmt.Sprintf("%s: a helper refusal's Code is %s, not one of the documented Code constants", src.at(lit), src.text(code)))
			}
			return true
		})
	}
	return refusedAt(problems)
}

func checkExitCodes(root string, codes []docConst) error {
	src, err := parseDir(root, cliDir)
	if err != nil {
		return err
	}
	documented := map[string]bool{}
	for _, c := range codes {
		documented[c.name] = true
	}
	returnsInt := func(t *ast.FuncType) bool {
		if t.Results == nil || len(t.Results.List) != 1 || len(t.Results.List[0].Names) > 1 {
			return false
		}
		id, ok := t.Results.List[0].Type.(*ast.Ident)
		return ok && id.Name == "int"
	}
	exitFuncs := map[string]bool{}
	for _, f := range src.files {
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil && returnsInt(fn.Type) {
				exitFuncs[fn.Name.Name] = true
			}
		}
	}
	var problems []string
	callbacks, err := secretFormExitCalls(src, exitFuncs)
	if err != nil {
		return err
	}
	allowed := func(e ast.Expr, mayReturnChildStatus bool) {
		switch v := e.(type) {
		case *ast.BasicLit:
			if v.Value == "0" || v.Value == "1" {
				return
			}
		case *ast.Ident:
			if documented[v.Name] {
				return
			}
		case *ast.CallExpr:
			if fun, ok := v.Fun.(*ast.Ident); ok && exitFuncs[fun.Name] {
				return
			}
			if callbacks[v] {
				return
			}
			if mayReturnChildStatus && childExitCodeCall(src, v) {
				return
			}
		}
		problems = append(problems, fmt.Sprintf("%s: exit code %s is not 0, 1 or one of the documented exit constants", src.at(e), src.text(e)))
	}
	var checkBody func(body *ast.BlockStmt, mayReturnChildStatus bool)
	checkBody = func(body *ast.BlockStmt, mayReturnChildStatus bool) {
		ast.Inspect(body, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.FuncLit:
				if returnsInt(x.Type) {
					checkBody(x.Body, false)
				}
				return false
			case *ast.ReturnStmt:
				if len(x.Results) != 1 {
					problems = append(problems, src.at(x)+": an exit code is one value")
					return true
				}
				allowed(x.Results[0], mayReturnChildStatus)
			}
			return true
		})
	}
	for _, f := range src.files {
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			if fn.Recv == nil && returnsInt(fn.Type) {
				checkBody(fn.Body, fn.Name.Name == "cmdExec")
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 1 {
				return true
			}
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Exit" {
				if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "os" {
					allowed(call.Args[0], false)
				}
			}
			return true
		})
	}
	storeExits, err := storeExitCalls(root)
	if err != nil {
		return err
	}
	problems = append(problems, storeExits...)
	return refusedAt(problems)
}

func childExitCodeCall(src *source, call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "ExitCode" || len(call.Args) != 1 {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok || pkg.Obj != nil {
		return false
	}
	dir, ok := importDir(src.fileOf(call), pkg.Name)
	return ok && dir == envoyDir+"/internal/procgroup"
}

func storeExitCalls(root string) ([]string, error) {
	var problems []string
	err := filepath.WalkDir(filepath.Join(root, storesDir), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) && path == filepath.Join(root, storesDir) {
				return fs.SkipDir
			}
			return err
		}
		if !d.IsDir() {
			return nil
		}
		if d.Name() == "testdata" {
			return fs.SkipDir
		}
		if !hasGoSource(path) {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		src, err := parseDir(root, rel)
		if err != nil {
			return err
		}
		for _, f := range src.files {
			ast.Inspect(f, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Exit" {
					if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "os" {
						problems = append(problems, fmt.Sprintf("%s: os.Exit in a store package, whose code runs in agent-secrets and cipherd alike; answer an error, which the binary's own code turns into a documented exit code", src.at(call)))
					}
				}
				return true
			})
		}
		return nil
	})
	return problems, err
}

func hasGoSource(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if name := e.Name(); !e.IsDir() && strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") {
			return true
		}
	}
	return false
}

func secretFormExitCalls(src *source, exitFuncs map[string]bool) (map[*ast.CallExpr]bool, error) {
	calls := map[*ast.CallExpr]bool{}
	var table *ast.CompositeLit
	var problems []string
	for _, file := range src.files {
		ast.Inspect(file, func(n ast.Node) bool {
			assign, ok := n.(*ast.AssignStmt)
			if !ok {
				return true
			}
			for _, lhs := range assign.Lhs {
				id, ok := lhs.(*ast.Ident)
				if !ok || id.Name != "secretForms" {
					continue
				}
				if len(assign.Lhs) != 1 || len(assign.Rhs) != 1 {
					problems = append(problems, src.at(assign)+": secretForms must have one literal table")
					continue
				}
				lit, ok := assign.Rhs[0].(*ast.CompositeLit)
				if !ok || table != nil {
					problems = append(problems, src.at(assign)+": secretForms must have one literal table")
					continue
				}
				table = lit
			}
			return true
		})
	}
	if table == nil {
		return calls, refusedAt(problems)
	}
	array, ok := table.Type.(*ast.ArrayType)
	if !ok {
		return nil, fmt.Errorf("%s: secretForms must be a slice of secretForm", src.at(table))
	}
	element, ok := array.Elt.(*ast.Ident)
	if !ok || element.Name != "secretForm" || array.Len != nil {
		return nil, fmt.Errorf("%s: secretForms must be a slice of secretForm", src.at(table))
	}
	for _, item := range table.Elts {
		row, ok := item.(*ast.CompositeLit)
		if !ok || len(row.Elts) != 2 {
			problems = append(problems, src.at(item)+": a secret form needs help and an exit-code handler")
			continue
		}
		handler, ok := row.Elts[1].(*ast.Ident)
		if !ok || !exitFuncs[handler.Name] {
			problems = append(problems, src.at(row)+": a secret form's handler must be a checked local exit-code function")
		}
	}
	for _, file := range src.files {
		ast.Inspect(file, func(n ast.Node) bool {
			loop, ok := n.(*ast.RangeStmt)
			if !ok {
				return true
			}
			tableName, ok := loop.X.(*ast.Ident)
			row, rowOK := loop.Value.(*ast.Ident)
			if !ok || tableName.Name != "secretForms" || !rowOK {
				return true
			}
			ast.Inspect(loop.Body, func(n ast.Node) bool {
				if assign, ok := n.(*ast.AssignStmt); ok {
					for _, lhs := range assign.Lhs {
						ast.Inspect(lhs, func(n ast.Node) bool {
							if id, ok := n.(*ast.Ident); ok && id.Obj == row.Obj {
								problems = append(problems, src.at(lhs)+": a secret form's registered handler cannot be reassigned")
							}
							return true
						})
					}
				}
				if call, ok := n.(*ast.CallExpr); ok {
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "run" {
						if id, ok := sel.X.(*ast.Ident); ok && id.Obj == row.Obj {
							calls[call] = true
						}
					}
				}
				return true
			})
			return true
		})
	}
	return calls, refusedAt(problems)
}

func refusedAt(problems []string) error {
	if len(problems) == 0 {
		return nil
	}
	return fmt.Errorf("%s", strings.Join(problems, "\n"))
}

func (s *source) text(e ast.Expr) string {
	var b strings.Builder
	if err := printer.Fprint(&b, s.fset, e); err != nil {
		return fmt.Sprintf("%T", e)
	}
	return b.String()
}
