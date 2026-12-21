package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"path"
	"sort"
	"strconv"
	"strings"
)

type span struct{ first, last int }
type function struct {
	body        *ast.BlockStmt
	file, name  string
	first, last int
}
type sourceFile struct {
	syntax   *ast.File
	testwait map[string]bool
}
type program struct {
	fset      *token.FileSet
	files     map[string]sourceFile
	info      *types.Info
	functions map[*ast.FuncDecl]*function
	literals  map[*ast.FuncLit]*function
	named     map[string]*function
	values    map[types.Object]ast.Expr
}
type cleanupRow struct {
	file                  string
	first, last, register int
	waits, reason         string
	form                  bool
}

type importStub map[string]*types.Package

func (i importStub) Import(name string) (*types.Package, error) {
	if p := i[name]; p != nil {
		return p, nil
	}
	p := types.NewPackage(name, path.Base(name))
	p.MarkComplete()
	i[name] = p
	return p, nil
}

func parsePackage(bodies map[string][]byte) (*program, error) {
	p := &program{fset: token.NewFileSet(), files: map[string]sourceFile{}, functions: map[*ast.FuncDecl]*function{}, literals: map[*ast.FuncLit]*function{}, named: map[string]*function{}, values: map[types.Object]ast.Expr{}}
	var syntax []*ast.File
	names := make([]string, 0, len(bodies))
	for name := range bodies {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		f, err := parser.ParseFile(p.fset, name, bodies[name], 0)
		if err != nil {
			return nil, err
		}
		aliases := map[string]bool{}
		for _, im := range f.Imports {
			value, err := strconv.Unquote(im.Path.Value)
			if err != nil {
				return nil, err
			}
			if !strings.HasSuffix(value, "/testwait") {
				continue
			}
			alias := "testwait"
			if im.Name != nil {
				alias = im.Name.Name
			}
			aliases[alias] = true
		}
		p.files[name] = sourceFile{f, aliases}
		syntax = append(syntax, f)
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncDecl:
				if n.Body != nil {
					fn := p.newFunction(name, n.Name.Name, n.Body, n.Pos(), n.End())
					p.functions[n] = fn
					if n.Recv == nil {
						p.named[n.Name.Name] = fn
					}
				}
			case *ast.FuncLit:
				p.literals[n] = p.newFunction(name, "closure", n.Body, n.Pos(), n.End())
			}
			return true
		})
	}
	p.info = &types.Info{Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
	config := types.Config{Importer: importStub{}, Error: func(error) {}, DisableUnusedImportCheck: true}
	if len(syntax) > 0 {
		_, _ = config.Check("listing/"+syntax[0].Name.Name, p.fset, syntax, p.info)
	}
	for _, f := range syntax {
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.AssignStmt:
				for i, lhs := range n.Lhs {
					id, ok := lhs.(*ast.Ident)
					if !ok || i >= len(n.Rhs) {
						continue
					}
					if obj := p.object(id); obj != nil {
						if _, set := p.values[obj]; !set {
							p.values[obj] = n.Rhs[i]
						}
					}
				}
			case *ast.ValueSpec:
				for i, id := range n.Names {
					if i < len(n.Values) {
						if obj := p.object(id); obj != nil {
							p.values[obj] = n.Values[i]
						}
					}
				}
			}
			return true
		})
	}
	return p, nil
}

func (p *program) newFunction(file, name string, body *ast.BlockStmt, start, end token.Pos) *function {
	return &function{body, file, name, p.fset.Position(start).Line, p.fset.Position(end).Line}
}
func (p *program) object(id *ast.Ident) types.Object {
	if obj := p.info.Uses[id]; obj != nil {
		return obj
	}
	return p.info.Defs[id]
}
func (p *program) initializer(id *ast.Ident) ast.Expr {
	if obj := p.object(id); obj != nil {
		if value := p.values[obj]; value != nil {
			return value
		}
	}
	if id.Obj == nil {
		return nil
	}
	switch declaration := id.Obj.Decl.(type) {
	case *ast.AssignStmt:
		for i, lhs := range declaration.Lhs {
			if named, ok := lhs.(*ast.Ident); ok && named.Obj == id.Obj && i < len(declaration.Rhs) {
				return declaration.Rhs[i]
			}
		}
	case *ast.ValueSpec:
		for i, named := range declaration.Names {
			if named.Obj == id.Obj && i < len(declaration.Values) {
				return declaration.Values[i]
			}
		}
	}
	return nil
}
func (p *program) resolve(expr ast.Expr, seen map[types.Object]bool) *function {
	switch e := expr.(type) {
	case *ast.FuncLit:
		return p.literals[e]
	case *ast.ParenExpr:
		return p.resolve(e.X, seen)
	case *ast.IndexExpr:
		return p.resolve(e.X, seen)
	case *ast.IndexListExpr:
		return p.resolve(e.X, seen)
	case *ast.CallExpr:
		if selector, ok := e.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "OnceFunc" && len(e.Args) == 1 {
			return p.resolve(e.Args[0], seen)
		}
	case *ast.Ident:
		obj := p.object(e)
		if value := p.initializer(e); value != nil {
			if obj != nil {
				if seen[obj] {
					return nil
				}
				seen[obj] = true
			}
			return p.resolve(value, seen)
		}
		if fn, ok := obj.(*types.Func); ok {
			for decl, node := range p.functions {
				if p.info.Defs[decl.Name] == fn {
					return node
				}
			}
		}
		if obj == nil {
			return p.named[e.Name]
		}
	case *ast.SelectorExpr:
		if selection := p.info.Selections[e]; selection != nil {
			for decl, node := range p.functions {
				if p.info.Defs[decl.Name] == selection.Obj() {
					return node
				}
			}
		}
	}
	return nil
}

func selector(expr ast.Expr) (*ast.SelectorExpr, bool) {
	switch e := expr.(type) {
	case *ast.SelectorExpr:
		return e, true
	case *ast.IndexExpr:
		return selector(e.X)
	case *ast.IndexListExpr:
		return selector(e.X)
	}
	return nil, false
}
func (p *program) waitName(file string, expr ast.Expr) string {
	s, ok := selector(expr)
	if !ok {
		return ""
	}
	id, ok := s.X.(*ast.Ident)
	if !ok || !p.files[file].testwait[id.Name] {
		return ""
	}
	switch s.Sel.Name {
	case "Receive", "Received", "Until", "UntilChanged", "Returns", "Context", "Next", "UntilGiveUp", "GiveUpAt", "HeldBeforeGiveUp":
		return s.Sel.Name
	}
	return ""
}
func walkBody(body *ast.BlockStmt, visit func(ast.Node)) {
	ast.Inspect(body, func(n ast.Node) bool {
		if n == nil {
			return false
		}
		switch n.(type) {
		case *ast.FuncLit, *ast.GoStmt:
			return false
		}
		visit(n)
		return true
	})
}
func (p *program) directWaits(fn *function) []string {
	var result []string
	walkBody(fn.body, func(n ast.Node) {
		if call, ok := n.(*ast.CallExpr); ok {
			if name := p.waitName(fn.file, call.Fun); name != "" {
				result = append(result, fmt.Sprintf("%s:%d %s", fn.file, p.fset.Position(call.Pos()).Line, name))
			}
		}
	})
	return result
}
func (p *program) reached(fn *function, seen map[*function]bool) []*function {
	if fn == nil || seen[fn] {
		return nil
	}
	seen[fn] = true
	result := []*function{fn}
	walkBody(fn.body, func(n ast.Node) {
		if call, ok := n.(*ast.CallExpr); ok {
			if next := p.resolve(call.Fun, map[types.Object]bool{}); next != nil {
				result = append(result, p.reached(next, seen)...)
			}
		}
	})
	return result
}
func intersects(file string, first, last int, changed map[string][]span) bool {
	for _, s := range changed[file] {
		if first <= s.last && s.first <= last {
			return true
		}
	}
	return false
}

func (p *program) cleanups(changed map[string][]span) []cleanupRow {
	var rows []cleanupRow
	for file, source := range p.files {
		if !strings.HasSuffix(file, "_test.go") {
			continue
		}
		ast.Inspect(source.syntax, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 1 {
				return true
			}
			s, ok := selector(call.Fun)
			if !ok || s.Sel.Name != "Cleanup" {
				return true
			}
			fn := p.resolve(call.Args[0], map[types.Object]bool{})
			if fn == nil {
				return true
			}
			register := p.fset.Position(call.Pos()).Line
			first, last := register, p.fset.Position(call.End()).Line
			if _, literal := call.Args[0].(*ast.FuncLit); literal {
				first = register
			} else if fn.file == file {
				if fn.first < first {
					first = fn.first
				}
				if fn.last > last {
					last = fn.last
				}
			}
			reached := p.reached(fn, map[*function]bool{})
			touched := intersects(file, first, last, changed)
			var waits []string
			form := true
			for _, helper := range reached {
				if strings.HasSuffix(helper.file, "_test.go") && intersects(helper.file, helper.first, helper.last, changed) {
					touched = true
				}
				direct := p.directWaits(helper)
				for _, wait := range direct {
					waits = append(waits, helper.name+" -> "+wait)
				}
				if len(direct) > 0 && !p.w7Form(helper) {
					form = false
				}
			}
			if !touched || len(waits) == 0 {
				return true
			}
			sort.Strings(waits)
			reason := "give-up wait remains, with CleanupShare only after Failed()"
			if !form {
				reason = "no failed-only CleanupShare branch with a passing-path give-up wait"
			}
			rows = append(rows, cleanupRow{file, first, last, register, strings.Join(waits, "; "), reason, form})
			return true
		})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].file != rows[j].file {
			return rows[i].file < rows[j].file
		}
		return rows[i].register < rows[j].register
	})
	return rows
}

func (p *program) failedSign(expr ast.Expr, seen map[types.Object]bool) int {
	switch e := expr.(type) {
	case *ast.ParenExpr:
		return p.failedSign(e.X, seen)
	case *ast.UnaryExpr:
		if e.Op == token.NOT {
			return -p.failedSign(e.X, seen)
		}
	case *ast.CallExpr:
		if s, ok := selector(e.Fun); ok && s.Sel.Name == "Failed" {
			return 1
		}
	case *ast.Ident:
		if obj := p.object(e); obj != nil && !seen[obj] {
			seen[obj] = true
			return p.failedSign(p.initializer(e), seen)
		}
	case *ast.BinaryExpr:
		if e.Op == token.LAND {
			if sign := p.failedSign(e.X, seen); sign > 0 {
				return sign
			}
			return p.failedSign(e.Y, seen)
		}
	}
	return 0
}
func (p *program) w7Form(fn *function) bool {
	var failedRegions, passingRegions []span
	add := func(sign int, region span) {
		if sign > 0 {
			failedRegions = append(failedRegions, region)
		} else {
			passingRegions = append(passingRegions, region)
		}
	}
	walkBody(fn.body, func(n ast.Node) {
		var list []ast.Stmt
		switch n := n.(type) {
		case *ast.IfStmt:
			sign := p.failedSign(n.Cond, map[types.Object]bool{})
			if sign == 0 {
				return
			}
			add(sign, span{int(n.Body.Pos()), int(n.Body.End())})
			if n.Else != nil {
				add(-sign, span{int(n.Else.Pos()), int(n.Else.End())})
			}
			return
		case *ast.BlockStmt:
			list = n.List
		case *ast.CaseClause:
			list = n.Body
		case *ast.CommClause:
			list = n.Body
		}
		for i, stmt := range list {
			branch, ok := stmt.(*ast.IfStmt)
			if !ok || branch.Else != nil || i+1 == len(list) || !endsInReturn(branch.Body) {
				continue
			}
			// A branch that returns leaves the rest of its block to the other outcome of Failed().
			if sign := p.failedSign(branch.Cond, map[types.Object]bool{}); sign != 0 {
				add(-sign, span{int(list[i+1].Pos()), int(list[len(list)-1].End())})
			}
		}
	})
	inside := func(pos token.Pos, regions []span) bool {
		for _, r := range regions {
			if int(pos) >= r.first && int(pos) <= r.last {
				return true
			}
		}
		return false
	}
	shares, normalWait := 0, false
	safe := true
	walkBody(fn.body, func(n ast.Node) {
		if s, ok := n.(*ast.SelectorExpr); ok && s.Sel.Name == "CleanupShare" {
			if id, ok := s.X.(*ast.Ident); ok && p.files[fn.file].testwait[id.Name] {
				shares++
				if !inside(s.Pos(), failedRegions) || inside(s.Pos(), passingRegions) {
					safe = false
				}
			}
		}
		if call, ok := n.(*ast.CallExpr); ok {
			name := p.waitName(fn.file, call.Fun)
			if (name == "Receive" || name == "Received" || name == "Returns") && !inside(call.Pos(), failedRegions) {
				normalWait = true
			}
		}
	})
	return shares > 0 && safe && normalWait
}

func endsInReturn(body *ast.BlockStmt) bool {
	if len(body.List) == 0 {
		return false
	}
	_, ok := body.List[len(body.List)-1].(*ast.ReturnStmt)
	return ok
}
