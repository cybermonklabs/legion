package main

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

const cobraPath = "github.com/spf13/cobra"

type reachCommand struct {
	use                 string
	run, runE           []*ssa.Function
	runBuilt, runEBuilt []token.Pos
	args                []*ssa.Function
	pre                 []*ssa.Function
	children            []*reachCommand
}

func (c *reachCommand) name() string {
	fields := strings.Fields(c.use)
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}

type commandValue struct {
	constant  constant.Value
	command   *reachCommand
	functions []*ssa.Function
	items     []commandValue
	fields    map[string]commandValue
	built     []token.Pos
}

func commandText(s string) commandValue { return commandValue{constant: constant.MakeString(s)} }

func (v commandValue) text() string {
	if v.constant != nil && v.constant.Kind() == constant.String {
		return constant.StringVal(v.constant)
	}
	return ""
}

func (v commandValue) index() int {
	if v.constant != nil && v.constant.Kind() == constant.Int {
		if n, exact := constant.Int64Val(v.constant); exact && int64(int(n)) == n {
			return int(n)
		}
	}
	return -1
}

func commandType(t types.Type) bool {
	t = types.Unalias(t)
	if pointer, ok := t.(*types.Pointer); ok {
		t = types.Unalias(pointer.Elem())
	}
	named, ok := t.(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == cobraPath && named.Obj().Name() == "Command"
}

type commandScan struct {
	world    *world
	closures map[token.Pos]*ssa.Function
	active   map[*ssa.Function]bool
}

type commandFrame struct {
	*commandScan
	info   *types.Info
	values map[types.Object]commandValue
}

func (w *world) cobraEntries(pkg *ssa.Package) []entryRoot {
	scan := &commandScan{world: w, closures: map[token.Pos]*ssa.Function{}, active: map[*ssa.Function]bool{}}
	var indexClosures func(*ssa.Function)
	indexClosures = func(fn *ssa.Function) {
		for _, closure := range fn.AnonFuncs {
			scan.closures[closure.Pos()] = closure
			indexClosures(closure)
		}
	}
	for _, fn := range w.functions {
		indexClosures(fn)
	}
	var entries []entryRoot
	var visit func(*reachCommand, string)
	seen := map[string]bool{}
	visit = func(cmd *reachCommand, parent string) {
		word := cmd.name()
		if word == "" {
			return
		}
		path := strings.TrimSpace(parent + " " + word)
		if seen[path] {
			return
		}
		seen[path] = true
		run, built := cmd.runE, cmd.runEBuilt
		if len(run) == 0 {
			run, built = cmd.run, cmd.runBuilt
		}
		if len(run) > 0 {
			entry := w.newEntry(path, slices.Concat(run, cmd.pre, cmd.args))
			entry.runners = run
			entry.builtBy = w.callLines(built)
			entry.command = true
			entry.children = len(cmd.children) > 0
			entries = append(entries, entry)
		}
		for _, child := range cmd.children {
			visit(child, path)
		}
	}
	for _, fn := range w.functions {
		results := fn.Signature.Results()
		if fn.Pkg != pkg || fn.Signature.Recv() != nil || results.Len() != 1 || !commandType(results.At(0).Type()) {
			continue
		}
		if root := scan.call(fn, nil).command; root != nil && root.name() == "legion" {
			visit(root, "")
		}
	}
	return entries
}

func (scan *commandScan) call(fn *ssa.Function, args []commandValue) commandValue {
	var body *ast.BlockStmt
	switch syntax := fn.Syntax().(type) {
	case *ast.FuncDecl:
		body = syntax.Body
	case *ast.FuncLit:
		body = syntax.Body
	}
	if body == nil || scan.active[fn] {
		return commandValue{}
	}
	file := scan.world.files[scan.world.fset.File(body.Pos())]
	if file.info == nil {
		return commandValue{}
	}
	scan.active[fn] = true
	defer delete(scan.active, fn)
	params := fn.Signature.Params()
	frame := commandFrame{commandScan: scan, info: file.info, values: map[types.Object]commandValue{}}
	for i := 0; i < min(params.Len(), len(args)); i++ {
		frame.values[params.At(i)] = args[i]
	}
	value, _ := frame.block(body.List)
	return value
}

func (f *commandFrame) block(stmts []ast.Stmt) (commandValue, token.Token) {
	for _, stmt := range stmts {
		switch s := stmt.(type) {
		case *ast.AssignStmt:
			if len(s.Lhs) != len(s.Rhs) {
				continue
			}
			values := f.arguments(s.Rhs)
			for i, target := range s.Lhs {
				f.assign(target, values[i])
			}
		case *ast.ExprStmt:
			f.eval(s.X)
		case *ast.DeclStmt:
			if decl, ok := s.Decl.(*ast.GenDecl); ok && decl.Tok == token.VAR {
				for _, spec := range decl.Specs {
					v := spec.(*ast.ValueSpec)
					for i := range min(len(v.Names), len(v.Values)) {
						f.assign(v.Names[i], f.eval(v.Values[i]))
					}
				}
			}
		case *ast.ReturnStmt:
			if len(s.Results) == 1 {
				return f.eval(s.Results[0]), token.RETURN
			}
			return commandValue{}, token.RETURN
		case *ast.RangeStmt:
			for i, item := range f.eval(s.X).items {
				f.assign(s.Key, commandValue{constant: constant.MakeInt64(int64(i))})
				f.assign(s.Value, item)
				value, flow := f.block(s.Body.List)
				if flow == token.RETURN {
					return value, flow
				}
				if flow == token.BREAK {
					break
				}
			}
		case *ast.IfStmt:
			if s.Init != nil {
				f.block([]ast.Stmt{s.Init})
			}
			cond := f.eval(s.Cond).constant
			if cond == nil || cond.Kind() != constant.Bool {
				continue
			}
			if constant.BoolVal(cond) {
				if value, flow := f.block(s.Body.List); flow != token.ILLEGAL {
					return value, flow
				}
			} else if s.Else != nil {
				if value, flow := f.block([]ast.Stmt{s.Else}); flow != token.ILLEGAL {
					return value, flow
				}
			}
		case *ast.BlockStmt:
			if value, flow := f.block(s.List); flow != token.ILLEGAL {
				return value, flow
			}
		case *ast.BranchStmt:
			return commandValue{}, s.Tok
		}
	}
	return commandValue{}, token.ILLEGAL
}

func (f *commandFrame) assign(target ast.Expr, value commandValue) {
	switch target := target.(type) {
	case *ast.Ident:
		if obj := f.info.ObjectOf(target); obj != nil && target.Name != "_" {
			f.values[obj] = value
		}
	case *ast.SelectorExpr:
		if cmd := f.eval(target.X).command; cmd != nil {
			setCommandField(cmd, target.Sel.Name, value)
		}
	}
}

func setCommandField(cmd *reachCommand, name string, value commandValue) {
	switch name {
	case "Use":
		cmd.use = value.text()
	case "Run":
		cmd.run, cmd.runBuilt = value.functions, value.built
	case "RunE":
		cmd.runE, cmd.runEBuilt = value.functions, value.built
	case "PreRun", "PreRunE":
		cmd.pre = append(cmd.pre, value.functions...)
	case "Args":
		cmd.args = value.functions
	}
}

func (f *commandFrame) arguments(exprs []ast.Expr) []commandValue {
	values := make([]commandValue, len(exprs))
	for i, expr := range exprs {
		values[i] = f.eval(expr)
	}
	return values
}

func (f *commandFrame) eval(expr ast.Expr) commandValue {
	if expr == nil {
		return commandValue{}
	}
	expr = ast.Unparen(expr)
	if c := f.info.Types[expr].Value; c != nil {
		return commandValue{constant: c}
	}
	switch e := expr.(type) {
	case *ast.BasicLit:
		return commandValue{constant: constant.MakeFromLiteral(e.Value, e.Kind, 0)}
	case *ast.Ident:
		obj := f.info.ObjectOf(e)
		if value, ok := f.values[obj]; ok {
			return value
		}
		if value, ok := obj.(*types.Var); ok && value.Pkg() != nil && value.Parent() == value.Pkg().Scope() {
			return f.global(value)
		}
		return f.function(obj)
	case *ast.SelectorExpr:
		if fields := f.eval(e.X).fields; fields != nil {
			return fields[e.Sel.Name]
		}
		return f.function(f.info.Uses[e.Sel])
	case *ast.FuncLit:
		if fn := f.closures[e.Pos()]; fn != nil {
			functions := []*ssa.Function{fn}
			var built []token.Pos
			ast.Inspect(e.Body, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok {
					captured := f.values[f.info.Uses[id]]
					functions = append(functions, captured.functions...)
					built = addBuilt(built, captured.built...)
				}
				return true
			})
			return commandValue{functions: functions, built: built}
		}
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			return f.eval(e.X)
		}
	case *ast.CompositeLit:
		if t := f.info.TypeOf(e); t != nil && commandType(t) {
			cmd := &reachCommand{}
			for _, term := range e.Elts {
				if field, ok := term.(*ast.KeyValueExpr); ok {
					setCommandField(cmd, field.Key.(*ast.Ident).Name, f.eval(field.Value))
				}
			}
			return commandValue{command: cmd}
		}
		return commandValue{items: f.arguments(e.Elts)}
	case *ast.CallExpr:
		return f.evalCall(e)
	case *ast.IndexExpr:
		items, index := f.eval(e.X).items, f.eval(e.Index).index()
		if index >= 0 && index < len(items) {
			return items[index]
		}
	case *ast.SliceExpr:
		items := f.eval(e.X).items
		lo, hi := 0, len(items)
		if e.Low != nil {
			lo = f.eval(e.Low).index()
		}
		if e.High != nil {
			hi = f.eval(e.High).index()
		}
		if 0 <= lo && lo <= hi && hi <= len(items) {
			return commandValue{items: items[lo:hi]}
		}
	case *ast.BinaryExpr:
		left, right := f.eval(e.X).constant, f.eval(e.Y).constant
		if left != nil && right != nil && left.Kind() == right.Kind() {
			switch e.Op {
			case token.ADD, token.SUB:
				return commandValue{constant: constant.BinaryOp(left, e.Op, right)}
			case token.EQL, token.NEQ:
				return commandValue{constant: constant.MakeBool(constant.Compare(left, e.Op, right))}
			}
		}
	}
	return commandValue{}
}

func (f *commandFrame) function(obj types.Object) commandValue {
	if fn, ok := obj.(*types.Func); ok && f.world.functions[fn] != nil {
		return commandValue{functions: []*ssa.Function{f.world.functions[fn]}}
	}
	return commandValue{}
}

func (f *commandFrame) evalCall(call *ast.CallExpr) commandValue {
	args := f.arguments(call.Args)
	if fn := sourceCallee(f.info, call); packagePath(fn) == "strings" && fn.Name() == "TrimPrefix" && len(args) == 2 {
		if args[0].constant != nil && args[1].constant != nil {
			return commandText(strings.TrimPrefix(args[0].text(), args[1].text()))
		}
		return commandValue{}
	}
	if id, ok := call.Fun.(*ast.Ident); ok {
		if builtin, ok := f.info.Uses[id].(*types.Builtin); ok && builtin.Name() == "len" && len(args) == 1 {
			return commandValue{constant: constant.MakeInt64(int64(len(args[0].items)))}
		}
	}
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
		if cmd := f.eval(sel.X).command; cmd != nil {
			switch sel.Sel.Name {
			case "AddCommand", "SetHelpCommand":
				if call.Ellipsis.IsValid() && len(args) == 1 {
					args = args[0].items
				}
				for _, arg := range args {
					if arg.command != nil {
						cmd.children = append(cmd.children, arg.command)
					}
				}
			case "Commands":
				items := make([]commandValue, 0, len(cmd.children))
				for _, child := range cmd.children {
					items = append(items, commandValue{command: child})
				}
				return commandValue{items: items}
			case "Name":
				return commandText(cmd.name())
			}
			return commandValue{}
		}
	}
	callee := f.eval(call.Fun)
	functions := callee.functions
	if len(functions) != 1 {
		return commandValue{}
	}
	fn := functions[0]
	if !commandHelper(fn.Signature) && !reachReturnsFunc(fn.Signature) {
		return commandValue{}
	}
	built := addBuilt(slices.Clone(callee.built), call.Pos())
	for _, arg := range args {
		built = addBuilt(built, arg.built...)
	}
	if fn.Signature.Variadic() && !call.Ellipsis.IsValid() {
		fixed := fn.Signature.Params().Len() - 1
		args = append(args[:fixed:fixed], commandValue{items: args[fixed:]})
	}
	value := f.call(fn, args)
	value.built = addBuilt(built, value.built...)
	return value
}

func addBuilt(built []token.Pos, calls ...token.Pos) []token.Pos {
	for _, c := range calls {
		if !slices.Contains(built, c) {
			built = append(built, c)
		}
	}
	return built
}

func (w *world) callLines(calls []token.Pos) []string {
	var out []string
	for _, c := range calls {
		if file := w.files[w.fset.File(c)]; file.name != "" {
			out = append(out, fmt.Sprintf("%s:%d", file.name, w.fset.Position(c).Line))
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func commandHelper(sig *types.Signature) bool {
	for i := range sig.Params().Len() {
		if commandType(sig.Params().At(i).Type()) {
			return true
		}
	}
	if sig.Results().Len() == 1 {
		result := sig.Results().At(0).Type()
		if callback, ok := result.Underlying().(*types.Signature); ok {
			return callback.Params().Len() > 0 && commandType(callback.Params().At(0).Type())
		}
		return commandType(result)
	}
	return false
}

func reachReturnsFunc(sig *types.Signature) bool {
	if sig.Results().Len() != 1 {
		return false
	}
	_, ok := sig.Results().At(0).Type().Underlying().(*types.Signature)
	return ok
}

func (f *commandFrame) global(obj *types.Var) commandValue {
	file := f.world.files[f.world.fset.File(obj.Pos())]
	if file.info == nil {
		return commandValue{}
	}
	parsed, err := parser.ParseFile(token.NewFileSet(), file.name, file.text, parser.SkipObjectResolution)
	if err != nil {
		return commandValue{}
	}
	for _, decl := range parsed.Decls {
		if decl, ok := decl.(*ast.GenDecl); ok && decl.Tok == token.VAR {
			for _, spec := range decl.Specs {
				value := spec.(*ast.ValueSpec)
				for i, name := range value.Names {
					if name.Name == obj.Name() && i < len(value.Values) {
						return commandLiteral(value.Values[i], obj.Type())
					}
				}
			}
		}
	}
	return commandValue{}
}

func commandLiteral(expr ast.Expr, t types.Type) commandValue {
	switch e := expr.(type) {
	case *ast.BasicLit:
		return commandValue{constant: constant.MakeFromLiteral(e.Value, e.Kind, 0)}
	case *ast.CompositeLit:
		switch t := t.Underlying().(type) {
		case *types.Slice:
			var items []commandValue
			for _, item := range e.Elts {
				items = append(items, commandLiteral(item, t.Elem()))
			}
			return commandValue{items: items}
		case *types.Struct:
			fields := map[string]commandValue{}
			for i, expr := range e.Elts {
				if kv, ok := expr.(*ast.KeyValueExpr); ok {
					for j := range t.NumFields() {
						field := t.Field(j)
						if field.Name() == kv.Key.(*ast.Ident).Name {
							fields[field.Name()] = commandLiteral(kv.Value, field.Type())
						}
					}
				} else if i < t.NumFields() {
					field := t.Field(i)
					fields[field.Name()] = commandLiteral(expr, field.Type())
				}
			}
			return commandValue{fields: fields}
		}
	}
	return commandValue{}
}
