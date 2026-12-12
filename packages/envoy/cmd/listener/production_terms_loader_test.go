package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/testcheckout"
)

// writerProgram is internal/session, internal/store and cmd/listener, type-checked from source.
type writerProgram struct {
	fset *token.FileSet
	info *types.Info
	// root is packages/envoy in the checkout, which the positions this test reports are relative
	// to.
	root string
	// files are the production files of the three packages, by import path.
	files map[string][]*ast.File
	// functions are the three packages' declared functions and methods with a body.
	functions map[*types.Func]*writerFunction
	byName    map[string]*writerFunction
	// params maps each parameter of a declared function to it; literalParams maps each parameter
	// of a function literal to the literal.
	params        map[*types.Var]writerParam
	literalParams map[*types.Var]*ast.FuncLit
	// assigned is what each local variable is set to, and fieldSets what each struct field is set
	// to, in a composite literal or an assignment.
	assigned  map[*types.Var][]writerValue
	fieldSets map[*types.Var][]writerValue
	// callers are the production calls of each function of the three packages.
	callers map[*types.Func][]writerCall
	// heads are the function literals kvchunk.Write alone calls: each reaches Write's head argument
	// (reachHeads) and is used nowhere but as such an argument (headOnly). Write calls such a
	// literal with the handle that Write call was handed, so resolveHandle reads a write through
	// the literal's handle parameter at the Write call. A literal outside heads is called by
	// whoever holds it, with a handle of that caller's choosing: so is a literal Write is handed
	// that is also called, passed or kept anywhere else.
	heads map[*ast.FuncLit]bool
	// literalUses is where each function literal stands, and variableUses where each use of a
	// variable of function type stands, which headOnly reads. They hold these expressions alone,
	// not the parent of every node: the three packages are large.
	literalUses  map[*ast.FuncLit]writerUse
	variableUses map[*types.Var][]writerUse

	sent       types.Type
	counters   *types.Named
	sentSeries *types.Func
	// chunkWrite is kvchunk.Write, which writes a record's head through the head its caller hands
	// it, and chunkHead the index of that head among Write's parameters.
	chunkWrite *types.Func
	chunkHead  int
}

// writerFunction is one declared function or method of the three packages.
type writerFunction struct {
	object *types.Func
	decl   *ast.FuncDecl
	pkg    string
	name   string
}

type writerParam struct {
	in    *writerFunction
	index int
}

// writerValue is an expression a variable or field is set to, and the result of it the variable
// takes where the expression answers several.
type writerValue struct {
	value ast.Expr
	index int
	in    *writerFunction
}

// writerUse is where an expression stands: the nearest node above it that is not a parenthesis,
// and the expression under that node, which is the expression itself or the outermost parenthesis
// around it.
type writerUse struct {
	parent ast.Node
	child  ast.Expr
}

// writerCall is one production call: where it is, the function it is in, and what it calls.
type writerCall struct {
	call   *ast.CallExpr
	in     *writerFunction
	within string
}

// writerListedPackage is the part of go list -json the inventory reads.
type writerListedPackage struct {
	ImportPath string
	Dir        string
	GoFiles    []string
	Imports    []string
	Export     string
	Deps       []string
	Module     *struct{ Main bool }
}

// writerImporter type-checks from source the packages the inventory reads and every package of
// this module that imports one of them, since such a package's export data carries its own copy of
// their types, and imports every other package from its export data.
type writerImporter struct {
	fset     *token.FileSet
	listed   map[string]writerListedPackage
	exported types.Importer
	checked  map[string]*types.Package
	info     *types.Info
	files    map[string][]*ast.File
	problems []error
}

func (m *writerImporter) fromSource(pkg writerListedPackage) bool {
	switch pkg.ImportPath {
	case writerSessionPackage, writerStorePackage, writerListenerPackage:
		return true
	}
	if pkg.Module == nil || !pkg.Module.Main {
		return false
	}
	return slices.Contains(pkg.Deps, writerSessionPackage) || slices.Contains(pkg.Deps, writerStorePackage)
}

func (m *writerImporter) Import(path string) (*types.Package, error) {
	if pkg, ok := m.checked[path]; ok {
		return pkg, nil
	}
	listed, ok := m.listed[path]
	if !ok || !m.fromSource(listed) {
		return m.exported.Import(path)
	}
	var files []*ast.File
	for _, name := range listed.GoFiles {
		file, err := parser.ParseFile(m.fset, filepath.Join(listed.Dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		files = append(files, file)
	}
	// Only the three packages' syntax is read, so only theirs is recorded.
	var info *types.Info
	switch path {
	case writerSessionPackage, writerStorePackage, writerListenerPackage:
		info = m.info
		m.files[path] = files
	}
	config := types.Config{Importer: m, Error: func(err error) { m.problems = append(m.problems, err) }}
	pkg, _ := config.Check(path, m.fset, files, info)
	m.checked[path] = pkg
	return pkg, nil
}

// writerGoList runs go list in dir with args and decodes each package it lists.
func writerGoList(dir string, args ...string) ([]writerListedPackage, error) {
	command := exec.Command("go", append([]string{"list"}, args...)...)
	command.Dir = dir
	var stderr strings.Builder
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		return nil, fmt.Errorf("go list %s: %w\n%s", strings.Join(args, " "), err, stderr.String())
	}
	var listed []writerListedPackage
	decoder := json.NewDecoder(bytes.NewReader(output))
	for {
		var pkg writerListedPackage
		if err := decoder.Decode(&pkg); errors.Is(err, io.EOF) {
			return listed, nil
		} else if err != nil {
			return nil, fmt.Errorf("decode go list: %w", err)
		}
		listed = append(listed, pkg)
	}
}

// loadWriterProgram lists cmd/listener in the checkout, then the export data of every package it
// imports, without the listener's own (which go list would compile), and type-checks the three
// packages from the files on disk.
func loadWriterProgram() (*writerProgram, error) {
	dir, err := testcheckout.Find()
	if err != nil {
		return nil, err
	}
	root, err := filepath.Abs(filepath.Join(dir, "..", ".."))
	if err != nil {
		return nil, err
	}
	self, err := writerGoList(dir, "-json=ImportPath,Dir,GoFiles,Imports,Module", ".")
	if err != nil {
		return nil, err
	}
	if len(self) != 1 || self[0].ImportPath != writerListenerPackage {
		return nil, fmt.Errorf("go list . in %s listed %d packages, want %s alone", dir, len(self), writerListenerPackage)
	}
	deps, err := writerGoList(dir, append([]string{"-deps", "-export", "-json=ImportPath,Dir,GoFiles,Export,Deps,Module"}, self[0].Imports...)...)
	if err != nil {
		return nil, err
	}
	listed := map[string]writerListedPackage{writerListenerPackage: self[0]}
	for _, pkg := range deps {
		listed[pkg.ImportPath] = pkg
	}
	fset := token.NewFileSet()
	modules := &writerImporter{
		fset:   fset,
		listed: listed,
		exported: importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
			pkg, ok := listed[path]
			if !ok || pkg.Export == "" {
				return nil, fmt.Errorf("no export data for %s", path)
			}
			return os.Open(pkg.Export)
		}),
		checked: map[string]*types.Package{},
		info: &types.Info{
			Types:      map[ast.Expr]types.TypeAndValue{},
			Defs:       map[*ast.Ident]types.Object{},
			Uses:       map[*ast.Ident]types.Object{},
			Selections: map[*ast.SelectorExpr]*types.Selection{},
		},
		files: map[string][]*ast.File{},
	}
	listener, err := modules.Import(writerListenerPackage)
	if err != nil {
		return nil, fmt.Errorf("type-check cmd/listener: %w", err)
	}
	if len(modules.problems) > 0 {
		return nil, fmt.Errorf("type-check cmd/listener: %w", errors.Join(modules.problems...))
	}
	busPackage, err := modules.Import(writerBusPackage)
	if err != nil {
		return nil, err
	}
	chunkPackage, err := modules.Import(writerKVChunkPackage)
	if err != nil {
		return nil, err
	}
	program := &writerProgram{
		fset:          fset,
		info:          modules.info,
		root:          root,
		files:         modules.files,
		functions:     map[*types.Func]*writerFunction{},
		byName:        map[string]*writerFunction{},
		params:        map[*types.Var]writerParam{},
		literalParams: map[*types.Var]*ast.FuncLit{},
		assigned:      map[*types.Var][]writerValue{},
		fieldSets:     map[*types.Var][]writerValue{},
		callers:       map[*types.Func][]writerCall{},
	}
	sent, ok := busPackage.Scope().Lookup("Sent").(*types.TypeName)
	if !ok {
		return nil, errors.New("bus.Sent, the type of a write's series, is gone: point the inventory at its replacement")
	}
	program.sent = sent.Type()
	counters, ok := listener.Scope().Lookup("productionCheckCounters").(*types.TypeName)
	if !ok {
		return nil, errors.New("productionCheckCounters is gone: point the inventory at the counters that replaced it")
	}
	program.counters, _ = counters.Type().(*types.Named)
	if program.sentSeries, ok = listener.Scope().Lookup("sentSeries").(*types.Func); !ok {
		return nil, errors.New("sentSeries, which binds a label to a counter as a series, is gone: point the inventory at its replacement")
	}
	if program.chunkWrite, ok = chunkPackage.Scope().Lookup("Write").(*types.Func); !ok {
		return nil, errors.New("kvchunk.Write, which writes a record's head through the head its caller hands it, is gone: point the inventory at its replacement")
	}
	program.chunkHead = -1
	params := program.chunkWrite.Signature().Params()
	for index := range params.Len() {
		if params.At(index).Name() == "head" {
			program.chunkHead = index
		}
	}
	if program.chunkHead < 0 {
		return nil, errors.New("kvchunk.Write takes no head, the write of a record's head: point the inventory at what replaced it")
	}
	program.index()
	return program, nil
}

// writerFunctionName is a declared function's name as the inventory names it: its package's name,
// its receiver's type for a method, and its own (session.SessionRegistry.PutWithin,
// main.recordFollowedTopics).
func writerFunctionName(fn *types.Func) string {
	name := fn.Pkg().Name() + "."
	if receiver := fn.Signature().Recv(); receiver != nil {
		recv := receiver.Type()
		if pointer, ok := recv.(*types.Pointer); ok {
			recv = pointer.Elem()
		}
		if named, ok := recv.(*types.Named); ok {
			name += named.Obj().Name() + "."
		}
	}
	return name + fn.Name()
}

// writerFieldName is a struct field's name as writerHandleFields names it: its package's name, its
// struct type's and its own.
func writerFieldName(selection *types.Selection) string {
	recv := selection.Recv()
	if pointer, ok := recv.(*types.Pointer); ok {
		recv = pointer.Elem()
	}
	field := selection.Obj()
	if named, ok := recv.(*types.Named); ok {
		return named.Obj().Pkg().Name() + "." + named.Obj().Name() + "." + field.Name()
	}
	return field.Pkg().Name() + "." + field.Name()
}

// index records the three packages' functions, their parameters, what each variable and field is
// set to, every production call, and where each function literal and each use of a variable of
// function type stands, then the function literals kvchunk.Write alone calls (heads), from the
// head argument of each production call of Write (reachHeads). heads, literalUses and
// variableUses start empty on each call, since index runs again when a file is added
// (plantSessionFile, which resets only the maps it names) and they must be the ones the files
// now hold.
func (p *writerProgram) index() {
	p.literalUses = map[*ast.FuncLit]writerUse{}
	p.variableUses = map[*types.Var][]writerUse{}
	for path, files := range p.files {
		for _, file := range files {
			for _, declared := range file.Decls {
				decl, ok := declared.(*ast.FuncDecl)
				if !ok || decl.Body == nil {
					continue
				}
				object, ok := p.info.Defs[decl.Name].(*types.Func)
				if !ok {
					continue
				}
				fn := &writerFunction{object: object, decl: decl, pkg: path, name: writerFunctionName(object)}
				p.functions[object] = fn
				p.byName[fn.name] = fn
				index := 0
				for _, field := range decl.Type.Params.List {
					if len(field.Names) == 0 {
						index++
						continue
					}
					for _, name := range field.Names {
						if variable, ok := p.info.Defs[name].(*types.Var); ok {
							p.params[variable] = writerParam{in: fn, index: index}
						}
						index++
					}
				}
			}
		}
	}
	for _, files := range p.files {
		for _, file := range files {
			for _, declared := range file.Decls {
				var in *writerFunction
				if decl, ok := declared.(*ast.FuncDecl); ok {
					if object, ok := p.info.Defs[decl.Name].(*types.Func); ok {
						in = p.functions[object]
					}
				}
				p.indexNode(declared, in)
			}
		}
	}
	p.heads = map[*ast.FuncLit]bool{}
	seen := map[ast.Expr]bool{}
	for _, call := range p.callers[p.chunkWrite] {
		if p.chunkHead < len(call.call.Args) {
			p.reachHeads(call.call.Args[p.chunkHead], seen)
		}
	}
}

// reachHeads adds to heads each function literal expr carries that is used nowhere but as a head
// argument of kvchunk.Write (headOnly): expr itself where it is one; for a parameter of a declared
// function of the three packages, each argument a production call of that function hands it; for
// a local variable, each value it is set to that answers one result. Any other expression (a
// field, a call's result, a method value, a package-level variable) can be set where the walk
// does not look, so it reaches nothing: a literal that flows to Write only through one stays out
// of heads, and a write through its handle parameter fails the inventory. seen ends a loop
// through variables and parameters that carry each other.
func (p *writerProgram) reachHeads(expr ast.Expr, seen map[ast.Expr]bool) {
	expr = ast.Unparen(expr)
	if seen[expr] {
		return
	}
	seen[expr] = true
	switch e := expr.(type) {
	case *ast.FuncLit:
		if p.headOnly(e) {
			p.heads[e] = true
		}
	case *ast.Ident:
		variable, ok := p.info.Uses[e].(*types.Var)
		if !ok {
			return
		}
		if param, ok := p.params[variable]; ok {
			for _, caller := range p.callers[param.in.object] {
				if param.index < len(caller.call.Args) {
					p.reachHeads(caller.call.Args[param.index], seen)
				}
			}
			return
		}
		if variable.Parent() == nil || variable.Parent() == variable.Pkg().Scope() {
			return
		}
		for _, value := range p.assigned[variable] {
			if _, several := p.info.TypeOf(value.value).(*types.Tuple); !several {
				p.reachHeads(value.value, seen)
			}
		}
	}
}

// headOnly reports whether every use of lit is a head argument of kvchunk.Write (headUse). A
// literal that is also called, or passed or kept anywhere else, may be called there with a handle
// its caller chose, though Write is handed it too, so the walk cannot read that write at a Write
// call.
func (p *writerProgram) headOnly(lit *ast.FuncLit) bool {
	use, ok := p.literalUses[lit]
	return ok && p.headUse(use, map[*types.Var]bool{})
}

// headUse reports whether use, where a function literal or a variable that may hold one stands,
// is a head argument of kvchunk.Write: the argument at Write's head; an argument of a declared
// function of the three packages whose parameter there is used only as one; the value of a local
// variable, one value to each name, that is used only as one. The variable an assignment sets is
// not used there, so that use passes. Anything else does not: the literal or variable called, an
// argument of any other call, a comparison, a return, a field, an element of a composite literal,
// a package-level variable. seen holds the variables already judged for the literal, so a loop
// through variables and parameters that carry each other ends; a revisit passes, since the first
// visit judges that variable's uses.
func (p *writerProgram) headUse(use writerUse, seen map[*types.Var]bool) bool {
	var variable *types.Var
	switch parent := use.parent.(type) {
	case *ast.CallExpr:
		index := slices.Index(parent.Args, use.child)
		if index < 0 {
			return false
		}
		callee, _ := p.callee(parent)
		switch {
		case callee == nil:
			return false
		case callee == p.chunkWrite:
			return index == p.chunkHead
		case p.functions[callee] == nil:
			return false
		}
		params := callee.Signature().Params()
		return index < params.Len() && p.usedAsHead(params.At(index), seen)
	case *ast.AssignStmt:
		if slices.Contains(parent.Lhs, use.child) {
			return true
		}
		index := slices.Index(parent.Rhs, use.child)
		if index < 0 || len(parent.Lhs) != len(parent.Rhs) {
			return false
		}
		target, ok := ast.Unparen(parent.Lhs[index]).(*ast.Ident)
		if !ok {
			return false
		}
		object := p.info.Defs[target]
		if object == nil {
			object = p.info.Uses[target]
		}
		variable, _ = object.(*types.Var)
	case *ast.ValueSpec:
		index := slices.Index(parent.Values, use.child)
		if index < 0 || len(parent.Names) != len(parent.Values) {
			return false
		}
		variable, _ = p.info.Defs[parent.Names[index]].(*types.Var)
	default:
		return false
	}
	if variable == nil || variable.Parent() == nil || variable.Parent() == variable.Pkg().Scope() {
		return false
	}
	return p.usedAsHead(variable, seen)
}

// usedAsHead reports whether every use of variable, a local variable or a parameter, is a head
// argument of kvchunk.Write (headUse). Only the uses of a variable of function type are recorded
// (variableUses); a variable of any other type (an interface, the slice of a variadic parameter)
// holds the literal where the walk does not follow it, so it is not used only as a head.
func (p *writerProgram) usedAsHead(variable *types.Var, seen map[*types.Var]bool) bool {
	if _, ok := variable.Type().Underlying().(*types.Signature); !ok {
		return false
	}
	if seen[variable] {
		return true
	}
	seen[variable] = true
	for _, use := range p.variableUses[variable] {
		if !p.headUse(use, seen) {
			return false
		}
	}
	return true
}

// indexNode records what a declaration sets and calls. in is nil for a package-level declaration.
func (p *writerProgram) indexNode(node ast.Node, in *writerFunction) {
	var stack []ast.Node
	ast.Inspect(node, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		switch x := n.(type) {
		case *ast.FuncLit:
			p.literalUses[x] = useOf(stack)
			for _, field := range x.Type.Params.List {
				for _, name := range field.Names {
					if variable, ok := p.info.Defs[name].(*types.Var); ok {
						p.literalParams[variable] = x
					}
				}
			}
		case *ast.Ident:
			if variable, ok := p.info.Uses[x].(*types.Var); ok && !variable.IsField() {
				if _, ok := variable.Type().Underlying().(*types.Signature); ok {
					p.variableUses[variable] = append(p.variableUses[variable], useOf(stack))
				}
			}
		case *ast.AssignStmt:
			p.recordSets(x.Lhs, x.Rhs, in)
		case *ast.ValueSpec:
			lhs := make([]ast.Expr, len(x.Names))
			for index, name := range x.Names {
				lhs[index] = name
			}
			p.recordSets(lhs, x.Values, in)
		case *ast.CompositeLit:
			for _, element := range x.Elts {
				pair, ok := element.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				key, ok := pair.Key.(*ast.Ident)
				if !ok {
					continue
				}
				if field, ok := p.info.Uses[key].(*types.Var); ok && field.IsField() {
					p.fieldSets[field.Origin()] = append(p.fieldSets[field.Origin()], writerValue{value: pair.Value, in: in})
				}
			}
		case *ast.CallExpr:
			if callee, _ := p.callee(x); callee != nil && in != nil {
				p.callers[callee] = append(p.callers[callee], writerCall{call: x, in: in, within: literalWithin(stack)})
			}
		}
		return true
	})
}

// useOf is where the last node of stack, the path from a declaration to an expression, stands.
func useOf(stack []ast.Node) writerUse {
	child := stack[len(stack)-1].(ast.Expr)
	index := len(stack) - 2
	for {
		paren, ok := stack[index].(*ast.ParenExpr)
		if !ok {
			break
		}
		child, index = paren, index-1
	}
	return writerUse{parent: stack[index], child: child}
}

// recordSets records what each variable or field of lhs is set to by rhs.
func (p *writerProgram) recordSets(lhs, rhs []ast.Expr, in *writerFunction) {
	for index, target := range lhs {
		var set writerValue
		switch {
		case len(lhs) == len(rhs):
			set = writerValue{value: rhs[index], in: in}
		case len(rhs) == 1:
			set = writerValue{value: rhs[0], index: index, in: in}
		default:
			continue
		}
		switch t := ast.Unparen(target).(type) {
		case *ast.Ident:
			object := p.info.Defs[t]
			if object == nil {
				object = p.info.Uses[t]
			}
			if variable, ok := object.(*types.Var); ok && !variable.IsField() {
				p.assigned[variable] = append(p.assigned[variable], set)
			}
		case *ast.SelectorExpr:
			if selection, ok := p.info.Selections[t]; ok && selection.Kind() == types.FieldVal {
				if field, ok := selection.Obj().(*types.Var); ok {
					p.fieldSets[field.Origin()] = append(p.fieldSets[field.Origin()], set)
				}
			}
		}
	}
}

// literalWithin describes the innermost function literal of stack, the path from a declaration to
// a node, that is handed to a call: the call's function and its first argument where that is a
// string (HandleFunc("/v1/interests/unsubscribe")). It is empty for a node no such literal holds.
func literalWithin(stack []ast.Node) string {
	for index := len(stack) - 2; index > 0; index-- {
		lit, ok := stack[index].(*ast.FuncLit)
		if !ok {
			continue
		}
		call, ok := stack[index-1].(*ast.CallExpr)
		if !ok || !slices.Contains(call.Args, ast.Expr(lit)) {
			return ""
		}
		name := ""
		switch fun := ast.Unparen(call.Fun).(type) {
		case *ast.Ident:
			name = fun.Name
		case *ast.SelectorExpr:
			name = fun.Sel.Name
		}
		if first, ok := call.Args[0].(*ast.BasicLit); ok && first.Kind == token.STRING {
			name += "(" + first.Value + ")"
		}
		return name
	}
	return ""
}
