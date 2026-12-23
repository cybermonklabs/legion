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

type writerProgram struct {
	fset          *token.FileSet
	info          *types.Info
	root          string
	files         map[string][]*ast.File
	functions     map[*types.Func]*writerFunction
	byName        map[string]*writerFunction
	params        map[*types.Var]writerParam
	literalParams map[*types.Var]*ast.FuncLit
	assigned      map[*types.Var][]writerValue
	fieldSets     map[*types.Var][]writerValue
	callers       map[*types.Func][]writerCall
	heads         map[*ast.FuncLit]bool
	literalUses   map[*ast.FuncLit]writerUse
	variableUses  map[*types.Var][]writerUse

	sent       types.Type
	counters   *types.Named
	sentSeries *types.Func
	chunkWrite *types.Func
	chunkHead  int
}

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

type writerValue struct {
	value ast.Expr
	index int
	in    *writerFunction
}

type writerUse struct {
	parent ast.Node
	child  ast.Expr
}

type writerCall struct {
	call   *ast.CallExpr
	in     *writerFunction
	within string
}

type writerListedPackage struct {
	ImportPath string
	Dir        string
	GoFiles    []string
	Imports    []string
	Export     string
	Deps       []string
	Module     *struct{ Main bool }
}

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
		fset:  fset,
		info:  modules.info,
		root:  root,
		files: modules.files,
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

func (p *writerProgram) index() {
	p.functions = map[*types.Func]*writerFunction{}
	p.byName = map[string]*writerFunction{}
	p.params = map[*types.Var]writerParam{}
	p.literalParams = map[*types.Var]*ast.FuncLit{}
	p.assigned = map[*types.Var][]writerValue{}
	p.fieldSets = map[*types.Var][]writerValue{}
	p.callers = map[*types.Func][]writerCall{}
	p.heads = map[*ast.FuncLit]bool{}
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
	seen := map[ast.Expr]bool{}
	for _, call := range p.callers[p.chunkWrite] {
		if p.chunkHead < len(call.call.Args) {
			p.reachHeads(call.call.Args[p.chunkHead], seen)
		}
	}
}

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
			p.reachHeads(value.value, seen)
		}
	}
}

func (p *writerProgram) headOnly(lit *ast.FuncLit) bool {
	use, ok := p.literalUses[lit]
	return ok && p.headUse(use, map[*types.Var]bool{})
}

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
