//go:build !race

// The write guards are static: they read the module's source, so the race detector adds nothing
// to them, and leaving them out of the -race run spares that job building every dependency's
// export data a second time.

package api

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
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

// lockFunction is one function body the write guards read: a declared function or method, or a
// function literal.
type lockFunction struct {
	name   string
	object *types.Func
	site   string
	path   string
	sig    *types.Signature
	pkg    string
	body   *ast.BlockStmt
	source moduleSource
}

type lockGraph struct {
	root         string
	testPackages map[string]bool
	info         *types.Info
	// constants is the module's string constants (stringConstants), which a statement's SQL is
	// read through.
	constants map[string]string
	functions []*lockFunction
	named     map[string]*lockFunction
	// sources are the parsed files the graph was built from, which the write guards read every
	// route declaration off (tableRowsInSource).
	sources  []moduleSource
	declared map[*types.Func]*lockFunction
	literals map[*ast.FuncLit]*lockFunction
	// linked are the packages that run as the server: cmd/dispatch (guardServer) and each package
	// it imports, directly or not, as go list lists them; and the guard fixtures, which stand for
	// server code.
	linked map[string]bool
	// stored are the functions this module assigns to each variable or struct field, which a
	// call through it runs.
	stored map[*types.Var][]*lockFunction
	// concrete are this module's named types that are not interfaces, the candidates for an
	// interface method call.
	concrete []types.Type
	// Parallel guards share the graph and may resolve new interface calls.
	implementationsMu sync.Mutex
	implementations   map[interfaceDispatch][]*lockFunction
}

type interfaceDispatch struct {
	method   *types.Func
	receiver types.Type
}

// listedPackage is the part of `go list -json` the guards read. DepOnly marks a package go list
// read only as a dependency of the patterns it was given, and Deps lists every package it
// imports, directly or not.
type listedPackage struct {
	ImportPath string
	Dir        string
	GoFiles    []string
	Deps       []string
	Export     string
	Module     *struct{ Main bool }
	DepOnly    bool
}

// moduleImporter type-checks this module's packages from source, recording their syntax and type
// information, and imports every other package from its export data.
type moduleImporter struct {
	fset      *token.FileSet
	importing map[string]bool
	listed    map[string]listedPackage
	exported  types.Importer
	checked   map[string]*types.Package
	info      *types.Info
	sources   []moduleSource
	problems  []error
}

func (m *moduleImporter) Import(path string) (*types.Package, error) {
	if pkg, ok := m.checked[path]; ok {
		return pkg, nil
	}
	listed, ok := m.listed[path]
	if m.importing[path] {
		return nil, fmt.Errorf("import cycle involving %s", path)
	}
	if !ok || listed.Module == nil || !listed.Module.Main {
		return m.exported.Import(path)
	}
	if m.importing != nil {
		m.importing[path] = true
		defer delete(m.importing, path)
	}
	var files []*ast.File
	for _, name := range listed.GoFiles {
		file, err := parser.ParseFile(m.fset, filepath.Join(listed.Dir, name), nil, 0)
		if err != nil {
			return nil, err
		}
		files = append(files, file)
		m.sources = append(m.sources, moduleSource{path: filepath.Join(listed.Dir, name), importPath: path, file: file, positions: m.fset})
	}
	config := types.Config{Importer: m, Error: func(err error) { m.problems = append(m.problems, err) }}
	pkg, _ := config.Check(path, m.fset, files, m.info)
	m.checked[path] = pkg
	return pkg, nil
}

// sharedCopyLockGraph is the write guards' call graph, built once per test binary: it runs go list
// and type-checks Dispatch's packages, including test support and the guard fixtures. Each test
// reports any build error.
var sharedCopyLockGraph = sync.OnceValues(buildCopyLockGraph)

// buildCopyLockGraph reads the packages from its own go list and the files on disk, which
// `go test -overlay` does not reach: a mutation probe of a guard edits the file itself.
func buildCopyLockGraph() (*lockGraph, error) {
	root, modules, err := listModule(&types.Info{
		Types:      map[ast.Expr]types.TypeAndValue{},
		Defs:       map[*ast.Ident]types.Object{},
		Uses:       map[*ast.Ident]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
	}, "./internal/dispatch/...", "./cmd/dispatch", "./internal/dispatch/api/testdata/writeguards")
	if err != nil {
		return nil, err
	}
	modules.importing = map[string]bool{}
	for _, path := range slices.Sorted(maps.Keys(modules.listed)) {
		if modules.listed[path].DepOnly {
			continue
		}
		if _, err := modules.Import(path); err != nil {
			return nil, fmt.Errorf("type-check %s: %w", path, err)
		}
	}
	if len(modules.problems) > 0 {
		return nil, fmt.Errorf("type-check the Dispatch server: %w", errors.Join(modules.problems...))
	}

	constants, err := stringConstants(modules.sources)
	if err != nil {
		return nil, err
	}
	return newLockGraph(root, modules, constants), nil
}

// listModule runs `go list -deps -export` over patterns in the envoy module's root in the checkout
// and returns that root with the importer of what it listed: each package of the module is
// type-checked from its source when imported, recording into info, and every other package is
// imported from its export data. Nothing is checked until a caller imports a package.
func listModule(info *types.Info, patterns ...string) (string, *moduleImporter, error) {
	dir, err := testcheckout.Find()
	if err != nil {
		return "", nil, err
	}
	root, err := filepath.Abs(filepath.Join(dir, "../../.."))
	if err != nil {
		return "", nil, err
	}
	command := exec.Command("go", append([]string{"list", "-deps", "-export", "-json=ImportPath,Dir,GoFiles,Export,Module,DepOnly,Deps"}, patterns...)...)
	command.Dir = root
	var stderr strings.Builder
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		return "", nil, fmt.Errorf("list %s: %w\n%s", strings.Join(patterns, " "), err, stderr.String())
	}
	listed := map[string]listedPackage{}
	decoder := json.NewDecoder(bytes.NewReader(output))
	for {
		var pkg listedPackage
		if err := decoder.Decode(&pkg); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return "", nil, fmt.Errorf("decode go list: %w", err)
		}
		listed[pkg.ImportPath] = pkg
	}
	fset := token.NewFileSet()
	return root, &moduleImporter{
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
		info:    info,
	}, nil
}

// newLockGraph builds the call graph over the packages modules type-checked from source: the
// module's concrete types, the candidates for an interface method call; every function, method
// and function literal (addFile); and the functions each variable and struct field stores
// (addStored).
func newLockGraph(root string, modules *moduleImporter, constants map[string]string) *lockGraph {
	graph := &lockGraph{
		root:            root,
		testPackages:    map[string]bool{},
		linked:          map[string]bool{guardServer: true, guardFixtures: true},
		info:            modules.info,
		sources:         modules.sources,
		constants:       constants,
		named:           map[string]*lockFunction{},
		declared:        map[*types.Func]*lockFunction{},
		literals:        map[*ast.FuncLit]*lockFunction{},
		stored:          map[*types.Var][]*lockFunction{},
		implementations: map[interfaceDispatch][]*lockFunction{},
	}
	for _, dep := range modules.listed[guardServer].Deps {
		graph.linked[dep] = true
	}
	for _, pkg := range modules.checked {
		// A test support package is a source root too, but its doubles cannot implement an
		// interface in the running server. Keep its files and omit it from dispatch targets. The
		// server's own package imports testing too (through net/http/httptest), so what tells
		// server code is that the server links it.
		if !graph.linked[pkg.Path()] && slices.Contains(modules.listed[pkg.Path()].Deps, "testing") {
			graph.testPackages[pkg.Path()] = true
			continue
		}
		for _, name := range pkg.Scope().Names() {
			typeName, ok := pkg.Scope().Lookup(name).(*types.TypeName)
			if !ok || typeName.IsAlias() || types.IsInterface(typeName.Type()) {
				continue
			}
			if named, ok := typeName.Type().(*types.Named); ok && named.TypeParams().Len() == 0 {
				graph.concrete = append(graph.concrete, named, types.NewPointer(named))
			}
		}
	}
	// A generic declaration has no method set for a particular interface until it is
	// instantiated. The checked source tells us which instantiations exist in this module.
	instances := map[*types.Named]bool{}
	for _, value := range modules.info.Types {
		typ := value.Type
		if ptr, ok := typ.(*types.Pointer); ok {
			typ = ptr.Elem()
		}
		if named, ok := typ.(*types.Named); ok && named.TypeArgs().Len() != 0 &&
			modules.checked[named.Obj().Pkg().Path()] != nil && !graph.testPackages[named.Obj().Pkg().Path()] &&
			!types.IsInterface(named) && !instances[named] {
			instances[named] = true
			graph.concrete = append(graph.concrete, named, types.NewPointer(named))
		}
	}
	for _, source := range modules.sources {
		graph.addFile(source)
	}
	for _, source := range modules.sources {
		graph.addStored(source)
	}
	return graph
}

// addFile registers every function, method and function literal source declares, including the
// literals in package-level declarations (var decode = func(...) {...}), which a call through the
// variable runs like any other stored function.
func (g *lockGraph) addFile(source moduleSource) {
	pkg := source.file.Name.Name
	for _, declared := range source.file.Decls {
		switch decl := declared.(type) {
		case *ast.GenDecl:
			g.addLiterals(source, pkg, decl, "package "+pkg, source.importPath)
		case *ast.FuncDecl:
			if decl.Body == nil {
				continue
			}
			object, ok := g.info.Defs[decl.Name].(*types.Func)
			if !ok {
				continue
			}
			name := functionName(object)
			fn := &lockFunction{name: name, site: name, path: object.Pkg().Path(), sig: object.Signature(), pkg: pkg, body: decl.Body, source: source, object: object}
			g.add(fn)
			g.named[fn.name] = fn
			g.declared[object] = fn
			g.addLiterals(source, pkg, decl.Body, fn.name, fn.path)
		}
	}
}

// addLiterals registers every function literal inside node, naming each after where it is.
func (g *lockGraph) addLiterals(source moduleSource, pkg string, node ast.Node, where, path string) {
	ast.Inspect(node, func(node ast.Node) bool {
		if lit, ok := node.(*ast.FuncLit); ok {
			sig, _ := g.info.TypeOf(lit.Type).(*types.Signature)
			fn := &lockFunction{
				name: fmt.Sprintf("the function literal at %s in %s", g.line(source, lit), where),
				site: where, path: path, sig: sig,
				pkg: pkg, body: lit.Body, source: source,
			}
			g.add(fn)
			g.literals[lit] = fn
		}
		return true
	})
}

func (g *lockGraph) add(fn *lockFunction) {
	g.functions = append(g.functions, fn)
}

func (g *lockGraph) line(source moduleSource, node ast.Node) string {
	path, err := filepath.Rel(g.root, source.path)
	if err != nil {
		path = source.path
	}
	return filepath.ToSlash(path) + ":" + strconv.Itoa(source.positions.Position(node.Pos()).Line)
}

// functionName is a declared function's name as the guards report it: docs.Service.SettleCopiesOf.
func functionName(fn *types.Func) string {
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

// addStored records the functions source stores in a variable or a struct field: assigned,
// declared with one, or written into a struct literal.
func (g *lockGraph) addStored(source moduleSource) {
	store := func(target types.Object, value ast.Expr) {
		variable, ok := target.(*types.Var)
		if !ok {
			return
		}
		if functions := g.functionValue(value); len(functions) > 0 {
			variable = variable.Origin()
			g.stored[variable] = append(g.stored[variable], functions...)
		}
	}
	ast.Inspect(source.file, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.AssignStmt:
			if len(n.Lhs) != len(n.Rhs) {
				break
			}
			for index, value := range n.Rhs {
				switch target := ast.Unparen(n.Lhs[index]).(type) {
				case *ast.Ident:
					if object := g.info.Defs[target]; object != nil {
						store(object, value)
					} else {
						store(g.info.Uses[target], value)
					}
				case *ast.SelectorExpr:
					if selection, ok := g.info.Selections[target]; ok {
						store(selection.Obj(), value)
					} else {
						store(g.info.Uses[target.Sel], value)
					}
				}
			}
		case *ast.ValueSpec:
			for index, value := range n.Values {
				if index < len(n.Names) {
					store(g.info.Defs[n.Names[index]], value)
				}
			}
		case *ast.KeyValueExpr:
			if key, ok := n.Key.(*ast.Ident); ok {
				store(g.info.Uses[key], n.Value)
			}
		}
		return true
	})
}

// resolve answers the bodies expr may run and the object it names, which functionValue reads to
// count no variable. A method selected on a value is resolved at that value's type
// (funcTargetsAt), so a call on an interface reaches each implementation.
func (g *lockGraph) resolve(expr ast.Expr) ([]*lockFunction, types.Object) {
	expr = ast.Unparen(expr)
	switch generic := expr.(type) {
	case *ast.IndexExpr:
		expr = ast.Unparen(generic.X)
	case *ast.IndexListExpr:
		expr = ast.Unparen(generic.X)
	}
	var object types.Object
	var receiver types.Type
	switch e := expr.(type) {
	case *ast.FuncLit:
		return g.literal(e), nil
	case *ast.Ident:
		object = g.info.Uses[e]
	case *ast.SelectorExpr:
		if selection, ok := g.info.Selections[e]; ok {
			object, receiver = selection.Obj(), selection.Recv()
		} else {
			object = g.info.Uses[e.Sel]
		}
	}
	switch named := object.(type) {
	case *types.Func:
		if receiver != nil {
			return g.funcTargetsAt(named, receiver), named
		}
		return g.funcTargets(named), named
	case *types.Var:
		return g.stored[named.Origin()], named
	}
	return nil, nil
}

// A route table names its handler only where the function is written in place, so
// functionValue counts nothing a variable or field stores.
func (g *lockGraph) functionValue(value ast.Expr) []*lockFunction {
	bodies, object := g.resolve(value)
	if _, variable := object.(*types.Var); variable {
		return nil
	}
	return bodies
}

// literal is the body lit runs. addFile registers every literal in the module's files, so none
// should be missing; one that is (a declaration shape addFile does not walk) yields nothing rather
// than a nil function a walk would dereference.
func (g *lockGraph) literal(lit *ast.FuncLit) []*lockFunction {
	if fn, ok := g.literals[lit]; ok {
		return []*lockFunction{fn}
	}
	return nil
}

// funcTargets is the module's bodies a call of fn runs: its own, or, for an interface method,
// every method of this module's types that implements it.
func (g *lockGraph) funcTargets(fn *types.Func) []*lockFunction {
	var receiver types.Type
	if recv := fn.Signature().Recv(); recv != nil {
		receiver = recv.Type()
	}
	return g.funcTargetsAt(fn, receiver)
}

func (g *lockGraph) funcTargetsAt(fn *types.Func, receiver types.Type) []*lockFunction {
	fn = fn.Origin()
	if recv := fn.Signature().Recv(); receiver != nil && !types.IsInterface(receiver) && recv != nil && types.IsInterface(recv.Type()) {
		receiver = recv.Type()
	}
	if receiver == nil || !types.IsInterface(receiver) {
		if body, ok := g.declared[fn]; ok {
			return []*lockFunction{body}
		}
		return nil
	}
	key := interfaceDispatch{fn, receiver}
	g.implementationsMu.Lock()
	cached, ok := g.implementations[key]
	g.implementationsMu.Unlock()
	if ok {
		return cached
	}
	var implementations []*lockFunction
	iface, _ := receiver.Underlying().(*types.Interface)
	for _, candidate := range g.concrete {
		if iface == nil || !types.Implements(candidate, iface) {
			continue
		}
		object, _, _ := types.LookupFieldOrMethod(candidate, true, fn.Pkg(), fn.Name())
		method, ok := object.(*types.Func)
		if !ok {
			continue
		}
		if body, ok := g.declared[method.Origin()]; ok && !slices.Contains(implementations, body) {
			implementations = append(implementations, body)
		}
	}
	g.implementationsMu.Lock()
	defer g.implementationsMu.Unlock()
	if cached, ok := g.implementations[key]; ok {
		return cached
	}
	g.implementations[key] = implementations
	return implementations
}

// sharedPool is the shared pool's type: its transactions take the commit step a keyed request's
// context carries (store.WithBeforeCommit), and its bare statements do not.
const sharedPool = "github.com/sjawhar/envoy/internal/dispatch/store.Pool"

// poolStatementReceivers are the types whose statement methods run SQL outside any transaction of
// the shared pool, so outside the commit step: the shared pool's own bare statements, and every
// pool or connection handed out beside it, whose transactions the step never joins either.
var poolStatementReceivers = map[string]bool{
	sharedPool:                             true,
	"github.com/jackc/pgx/v5/pgxpool.Pool": true,
	"github.com/jackc/pgx/v5/pgxpool.Conn": true,
	"github.com/jackc/pgx/v5.Conn":         true,
}

// sourceRow is one row of the route table as its source declares it, for the guards that read
// what a row's handler runs from that handler's source: the "<method> <pattern>" of every route the
// server mounts it as, and the expression the row names its handler by.
type sourceRow struct {
	names   []string
	handler ast.Expr
}

// returnedExpression reads a factory whose entire body returns one value. Other shapes
// must be handled explicitly rather than silently leaving a handler out of the guards.
func returnedExpression(body *ast.BlockStmt) ast.Expr {
	if len(body.List) == 1 {
		if ret, ok := body.List[0].(*ast.ReturnStmt); ok && len(ret.Results) == 1 {
			return ret.Results[0]
		}
	}
	return nil
}

// recoveryHandlerInSource follows a typed binding to the handler its writer factory returns.
// The v1 declaration wraps the binding in a function; the v2 row holds the binding itself.
func recoveryHandlerInSource(graph *lockGraph, binding ast.Expr) ast.Expr {
	if wrapper, ok := ast.Unparen(binding).(*ast.FuncLit); ok {
		binding = returnedExpression(wrapper.Body)
	}
	call, ok := ast.Unparen(binding).(*ast.CallExpr)
	if !ok {
		return nil
	}
	if selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
		method := graph.functionValue(selector)
		if len(method) != 1 || method[0] != graph.named["api.recoveryRoute.onlyWhen"] {
			return nil
		}
		call, ok = ast.Unparen(selector.X).(*ast.CallExpr)
		if !ok {
			return nil
		}
	}
	binder := graph.functionValue(call.Fun)
	if len(binder) != 1 || binder[0] != graph.named["api.bindRecoveryRoute"] || len(call.Args) != 4 {
		return nil
	}
	factory := graph.functionValue(call.Args[1])
	if len(factory) != 1 {
		return nil
	}
	return returnedExpression(factory[0].body)
}

// tableRowsInSource reads the table's routes from the source that declares them, since a handler
// read at run time is a function value and what these guards ask is what that function's source
// runs: each routeDecl or routeRow gives a method, pattern and a handler or typed recovery binding.
// A route is named by every route the server mounts it as, read off the table with
// its test hooks in: a route file at its pattern, a hook at its /api/v1 and its /api/v2/_test
// path, a routeRow at /api/v1 and /api/v2 where it is mounted there. Every route the table mounts
// is named by one route read here, so a declaration the read misses fails rather than leaving its
// route out.
func tableRowsInSource(t *testing.T, graph *lockGraph) []sourceRow {
	t.Helper()
	// Each mounted route, and whether it is the mount of a routeRow rather than a route file's, so
	// a routeRow is never named by a /api/v1 route at the same path (GET /api/v1 is a route file;
	// the routeRow of the index at /api/v2 writes no /api/v1 path).
	mounted := map[string]bool{}
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		mounted[route.Method+" "+route.Pattern] = route.columns
	}
	// methodOf is the method an http.Method constant names; any other expression, such as the
	// declaration's own Method that v1Route copies into a routeRow, names no route.
	methodOf := func(expression ast.Expr) (string, bool) {
		method, ok := ast.Unparen(expression).(*ast.SelectorExpr)
		if !ok || !strings.HasPrefix(method.Sel.Name, "Method") {
			return "", false
		}
		if pkg, ok := method.X.(*ast.Ident); !ok || pkg.Name != "http" {
			return "", false
		}
		return strings.ToUpper(strings.TrimPrefix(method.Sel.Name, "Method")), true
	}
	var rows []sourceRow
	named := map[string]bool{}
	add := func(declaring, method string, handler ast.Expr, columns bool, patterns ...string) {
		row := sourceRow{handler: handler}
		for _, pattern := range patterns {
			name := method + " " + pattern
			if isColumns, served := mounted[name]; served && isColumns == columns {
				row.names = append(row.names, name)
				named[name] = true
			}
		}
		if len(row.names) == 0 {
			t.Errorf("%s declares a %s route at %v that the server mounts at none of them", declaring, method, patterns)
			return
		}
		rows = append(rows, row)
	}
	for _, source := range graph.sources {
		if source.file.Name.Name != "api" || strings.HasSuffix(source.path, "_test.go") {
			continue
		}
		// declare reads one declaration, a routeDecl or a routeRow literal, kind naming which, and
		// adds the route it declares; a literal that names no http.Method constant declares none.
		declare := func(literal *ast.CompositeLit, kind string) {
			columns := map[string]ast.Expr{}
			for _, element := range literal.Elts {
				if pair, ok := element.(*ast.KeyValueExpr); ok {
					if key, ok := pair.Key.(*ast.Ident); ok {
						columns[key.Name] = pair.Value
					}
				}
			}
			if columns["Method"] == nil || columns["Pattern"] == nil {
				return
			}
			method, ok := methodOf(columns["Method"])
			if !ok {
				return
			}
			pattern, readable := literalText(columns["Pattern"], "api", graph.constants)
			if !readable {
				t.Errorf("%s holds a %s %s whose pattern the guard cannot read", source.path, method, kind)
				return
			}
			handler := columns["Handler"]
			if binding := columns["Recovery"]; binding != nil {
				handler = recoveryHandlerInSource(graph, binding)
			}
			if handler == nil || len(graph.functionValue(handler)) == 0 {
				t.Errorf("%s holds a %s %s whose handler the guard cannot read", source.path, method, pattern)
				return
			}
			if kind == "routeRow" {
				add(source.path, method, handler, true, "/api/v1"+pattern, "/api/v2"+pattern)
				return
			}
			patterns := []string{pattern}
			if hook, ok := columns["TestHook"].(*ast.Ident); ok && hook.Name == "true" {
				patterns = append(patterns, testHookV2Pattern(pattern))
			}
			add(source.path, method, handler, false, patterns...)
		}
		ast.Inspect(source.file, func(node ast.Node) bool {
			literal, ok := node.(*ast.CompositeLit)
			if !ok {
				return true
			}
			switch kind := literal.Type.(type) {
			case *ast.Ident:
				if kind.Name != "routeDecl" && kind.Name != "routeRow" {
					return true
				}
				declare(literal, kind.Name)
				return false
			case *ast.ArrayType:
				// A []routeRow literal's rows leave their type out.
				if element, ok := kind.Elt.(*ast.Ident); !ok || element.Name != "routeRow" {
					return true
				}
				for _, row := range literal.Elts {
					if row, ok := row.(*ast.CompositeLit); ok && row.Type == nil {
						declare(row, "routeRow")
					}
				}
				return false
			}
			return true
		})
	}
	for _, name := range slices.Sorted(maps.Keys(mounted)) {
		if !named[name] {
			t.Errorf("the guard reads no declaration off the source for %s, which the table mounts", name)
		}
	}
	if len(rows) == 0 {
		t.Fatal("the guard reads no route off the source (route files, routeRows)")
	}
	return rows
}

// ownCalls is every call fn's own body makes, a go statement's included, but none inside a function
// literal, a function of its own that runs where it is called or passed.
func ownCalls(fn *lockFunction) []*ast.CallExpr {
	var calls []*ast.CallExpr
	ast.Inspect(fn.body, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CallExpr:
			calls = append(calls, n)
		}
		return true
	})
	return calls
}

// moduleSource is one Go file of a package the graph type-checked from source, with that package's
// import path. positions is the file set it was parsed into, which turns a node's position into a
// line.
type moduleSource struct {
	path       string
	importPath string
	file       *ast.File
	positions  *token.FileSet
}

// stringConstants maps every package-level string constant of the module - and every `var` bound
// to the same shapes - to its value, keyed `<package>.<name>`, so a statement assembled from a
// shared row shape (`select ` + askRowColumns + askRowFrom + ...) is scanned with those pieces in
// place. The key carries the package because two packages may declare the same name over
// different SQL, and welding their values together would fabricate a statement that exists in
// neither.
//
// A constant is routinely written from another one - api's askRowColumns is docs.AskColumns plus
// its own columns - so the map is resolved to a fixpoint rather than in one pass: every
// declaration is re-read against the previous pass's map until a pass changes nothing. Resolving
// once would leave the inner constant a gap and drop its text from every statement built on the
// outer one. Dropping an ambiguous key can unresolve a chain that named it, so a pass takes keys
// away as well as adding them and the iteration is not monotone; it is bounded by the number of
// declarations and fails rather than spinning. It returns its error rather than failing a test, so
// the call graph, built once for the test binary, can keep it.
func stringConstants(sources []moduleSource) (map[string]string, error) {
	type declaration struct {
		pkg   string
		key   string
		value ast.Expr
	}
	var declarations []declaration
	for _, source := range sources {
		file := source.file
		for _, declared := range file.Decls {
			general, ok := declared.(*ast.GenDecl)
			if !ok || (general.Tok != token.CONST && general.Tok != token.VAR) {
				continue
			}
			for _, spec := range general.Specs {
				value, ok := spec.(*ast.ValueSpec)
				if !ok || len(value.Names) != len(value.Values) {
					continue
				}
				for index, name := range value.Names {
					declarations = append(declarations, declaration{
						pkg:   file.Name.Name,
						key:   file.Name.Name + "." + name.Name,
						value: value.Values[index],
					})
				}
			}
		}
	}
	constants := map[string]string{}
	for pass := 0; pass <= len(declarations); pass++ {
		resolved := map[string]string{}
		dropped := map[string]struct{}{}
		for _, declared := range declarations {
			text, ok := literalText(declared.value, declared.pkg, constants)
			if !ok {
				continue
			}
			if existing, clash := resolved[declared.key]; clash && existing != text {
				// Several directories declare a package of the same name (main,
				// config, store), so this key is not unique. Two different values
				// under it mean the name cannot be resolved: drop it and let it
				// render as a gap.
				dropped[declared.key] = struct{}{}
				delete(resolved, declared.key)
				continue
			}
			if _, gone := dropped[declared.key]; gone {
				continue
			}
			resolved[declared.key] = text
		}
		if maps.Equal(resolved, constants) {
			return constants, nil
		}
		constants = resolved
	}
	return nil, fmt.Errorf("string constants did not settle in %d passes", len(declarations)+1)
}

// literalText renders a string literal, or a `+` chain of literals and constants, as its text.
// A bare identifier resolves in pkg, its own package; a qualified one (docs.AskColumns) resolves
// in the package it names. Inside a `+` chain an operand that resolves to nothing renders as a
// gap, so a query built around a runtime value is still scanned for the parts that are known;
// on its own it is not text at all, so the expression holding it keeps being walked.
func literalText(expression ast.Expr, pkg string, constants map[string]string) (string, bool) {
	switch node := expression.(type) {
	case *ast.BasicLit:
		if node.Kind != token.STRING {
			return "", false
		}
		text, err := strconv.Unquote(node.Value)
		if err != nil {
			return "", false
		}
		return text, true
	case *ast.Ident:
		text, known := constants[pkg+"."+node.Name]
		return text, known
	case *ast.SelectorExpr:
		qualifier, ok := node.X.(*ast.Ident)
		if !ok {
			// A method call on an expression (tx.QueryRow(...).Scan) is not text, and
			// reporting it as text would prune the call holding the statement.
			return "", false
		}
		text, known := constants[qualifier.Name+"."+node.Sel.Name]
		return text, known
	case *ast.BinaryExpr:
		if node.Op != token.ADD {
			return "", false
		}
		left, leftOK := literalText(node.X, pkg, constants)
		right, rightOK := literalText(node.Y, pkg, constants)
		if !leftOK && !rightOK {
			return "", false
		}
		// An operand that resolves to nothing - a call, a runtime value, a constant whose
		// name is ambiguous - contributes its own string literals instead, joined by a
		// space, so a clause they spell is still part of the statement rather than a gap
		// that hides it: strings.Join([]string{"for update"}, "") reds, and so does
		// []string{"for", "update"}, which no single literal spells.
		// A spliced gap is padded on both sides, so a fragment can never weld itself to the
		// operand beyond it. Nothing is inserted when both operands resolve, so a keyword
		// split across a concatenation ("for upd" + "ate") stays one word and is refused.
		if !leftOK {
			left = " " + literalsWithin(node.X) + " "
		}
		if !rightOK {
			right = " " + literalsWithin(node.Y) + " "
		}
		return left + right, true
	}
	return "", false
}

// literalsWithin renders every string literal inside an expression the scan could not resolve,
// so the words of a clause built at runtime still reach the statement. It is deliberately loose,
// and that looseness is the second false-positive shape the lock-level check's own doc names: a
// literal that never reaches the query still lands in the scanned text, so it can supply either
// half of a match - the keyword or an owner table's name. Such a red is told apart the way that
// test's doc describes it: it reads as a word the statement did not spell.
func literalsWithin(expression ast.Expr) string {
	var parts []string
	ast.Inspect(expression, func(node ast.Node) bool {
		literal, ok := node.(*ast.BasicLit)
		if ok && literal.Kind == token.STRING {
			if text, err := strconv.Unquote(literal.Value); err == nil {
				parts = append(parts, text)
			}
		}
		return true
	})
	return strings.Join(parts, " ")
}
