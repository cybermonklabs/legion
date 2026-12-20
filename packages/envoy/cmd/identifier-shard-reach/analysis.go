package main

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/types/typeutil"

	"github.com/sjawhar/envoy/cmd/internal/routegraph"
)

// harnessFileRE names the harness's own files; the other tests of cmd/dispatch build into the same
// test binary.
var harnessFileRE = regexp.MustCompile(`^identifier_refusals_.*_test\.go$`)

// sideAnalysis is what the programs of one commit run, by shard. A declaration is keyed by its file,
// relative to the tree's root, and the line its declaration starts on (declKey). every holds each
// function every shard runs; routes, by shard, each function a shard's routes run; harness, each
// function of the harness's test binary or one it calls, by the shards whose cases run it;
// packages, each package by the shards that run any function of it; testDecls, each package-level
// declaration of a test file of cmd/dispatch by the shards whose cases read it; compiled, each Go
// file a program builds, by its package; embedded, each file a package embeds.
type sideAnalysis struct {
	kind      pairKind
	dir       string
	model     *model
	every     map[string]bool
	routes    map[string]shardSet
	harness   map[string]shardSet
	packages  map[string]shardSet
	testDecls map[string]shardSet
	compiled  map[string]string
	embedded  map[string]string
	// harnessOwners is the shards of each harness file: its owners, or every shard.
	harnessOwners map[string]shardSet
}

// analyzeSide loads the programs a shard's run builds from the tree at dir and walks them. A head
// commit builds Dispatch, its harness test binary (cmd/dispatch's tests with the e2e tag), the
// listener and the sign-in issuer; a main commit builds Dispatch and the listener. roots gives each
// shard's routes as "METHOD /pattern", and nil for a shard that takes every route.
func analyzeSide(kind pairKind, dir string, m *model, roots map[int][]string) (*sideAnalysis, error) {
	a := &sideAnalysis{
		kind: kind, dir: dir, model: m,
		every: map[string]bool{}, routes: map[string]shardSet{}, harness: map[string]shardSet{},
		packages: map[string]shardSet{}, testDecls: map[string]shardSet{}, compiled: map[string]string{},
		embedded: map[string]string{}, harnessOwners: map[string]shardSet{},
	}
	moduleDir := filepath.Join(dir, "packages", "envoy")
	env := append(os.Environ(), "GOWORK=off")
	type load struct {
		cfg      routegraph.LoadConfig
		patterns []string
	}
	loads := []load{{routegraph.LoadConfig{Dir: moduleDir, Env: env, Errors: os.Stderr}, []string{"./cmd/dispatch", "./cmd/listener"}}}
	if kind == headPair {
		loads = []load{
			{routegraph.LoadConfig{Dir: moduleDir, Tests: true, BuildFlags: []string{"-tags=e2e"}, Env: env, Errors: os.Stderr}, []string{"./cmd/dispatch"}},
			{routegraph.LoadConfig{Dir: moduleDir, Env: env, Errors: os.Stderr}, []string{"./cmd/listener", "./cmd/dev-oidc-issuer"}},
		}
	}
	for _, l := range loads {
		p, err := routegraph.Load(l.cfg, l.patterns...)
		if err != nil {
			return nil, fmt.Errorf("load %s at %s: %w", strings.Join(l.patterns, " "), dir, err)
		}
		for _, pkg := range p.Packages {
			if len(pkg.Errors) > 0 {
				return nil, fmt.Errorf("load %s at %s: %s does not build: %v", strings.Join(l.patterns, " "), dir, pkg.ID, pkg.Errors[0])
			}
		}
		if err := a.walk(p, roots); err != nil {
			return nil, err
		}
		notePeakMemory()
	}
	return a, nil
}

// rel is the file at pos relative to the tree's root, and false for a file outside it.
func (a *sideAnalysis) rel(fset *token.FileSet, pos token.Pos) (string, int, bool) {
	if !pos.IsValid() {
		return "", 0, false
	}
	p := fset.Position(pos)
	r, err := filepath.Rel(a.dir, p.Filename)
	if err != nil || strings.HasPrefix(r, "..") {
		return "", 0, false
	}
	return filepath.ToSlash(r), p.Line, true
}

// keyOf is the declaration fn's code is part of: its top-level function or method, or, for the
// package initializer and the closures its variables' initializers hold, the package itself
// ("init:<path>"), whose package-level declarations a change is judged by; false for a function the
// program made with no source.
func (a *sideAnalysis) keyOf(prog *ssa.Program, fn *ssa.Function) (string, bool) {
	if o := fn.Origin(); o != nil {
		fn = o
	}
	for fn.Parent() != nil {
		fn = fn.Parent()
	}
	if fn.Synthetic == "package initializer" && fn.Pkg != nil {
		return "init:" + fn.Pkg.Pkg.Path(), true
	}
	decl, ok := fn.Syntax().(*ast.FuncDecl)
	if !ok || fn.Synthetic != "" {
		return "", false
	}
	file, line, ok := a.rel(prog.Fset, decl.Pos())
	if !ok {
		return "", false
	}
	return file + ":" + strconv.Itoa(line), true
}

func pkgOf(fn *ssa.Function) string {
	if o := fn.Origin(); o != nil {
		fn = o
	}
	for fn.Parent() != nil {
		fn = fn.Parent()
	}
	if fn.Pkg == nil {
		return ""
	}
	return fn.Pkg.Pkg.Path()
}

// walk records what one program runs.
func (a *sideAnalysis) walk(p *routegraph.Program, roots map[int][]string) error {
	prog := p.SSA
	g := newGraph(prog)
	var testPkg *packages.Package
	for _, pkg := range p.Packages {
		for _, f := range pkg.CompiledGoFiles {
			if r, err := filepath.Rel(a.dir, f); err == nil && !strings.HasPrefix(r, "..") {
				a.compiled[filepath.ToSlash(r)] = pkg.PkgPath
			}
		}
		for _, f := range pkg.EmbedFiles {
			if r, err := filepath.Rel(a.dir, f); err == nil && !strings.HasPrefix(r, "..") {
				a.embedded[filepath.ToSlash(r)] = pkg.PkgPath
			}
		}
		if pkg.Name == "main" && pkg.ForTest == pkg.PkgPath && pkg.ID != pkg.PkgPath && strings.HasSuffix(pkg.PkgPath, "/cmd/dispatch") {
			testPkg = pkg
		}
	}

	var routes []routegraph.Route
	handlers := map[*ssa.Function]bool{}
	var everyRoots []*ssa.Function
	if p.API != nil {
		routes = routegraph.Routes(prog, p.API)
		for _, r := range routes {
			for _, f := range r.Roots {
				handlers[f] = true
			}
		}
		for _, name := range []string{"routeLayers", "routeHandler", "ServeHTTP"} {
			if f := routegraph.ServerMethod(prog, p.API, name); f != nil {
				everyRoots = append(everyRoots, f)
			}
		}
		everyRoots = append(everyRoots, keyedAndDecoder(prog, p.API)...)
	}
	for _, pkg := range p.Packages {
		if pkg.Name != "main" || pkg.ID != pkg.PkgPath {
			continue
		}
		sp := prog.Package(pkg.Types)
		if sp == nil {
			continue
		}
		for _, name := range []string{"main", "init"} {
			if f := sp.Func(name); f != nil {
				everyRoots = append(everyRoots, f)
			}
		}
	}

	// Every shard's run starts each program, so what starting runs is every shard's: the walk enters
	// a route's handler only where code it reaches calls it, never where a route table names it as
	// a value or a wrapper the program made for that value calls it. The harness's test binary
	// imports the API package too, whose route tables it holds but whose handlers it never runs.
	enters := func(from *ssa.Function, e edge) bool {
		return !handlers[e.to] || e.call && from.Synthetic == ""
	}
	seen := map[*ssa.Function]bool{}
	queue := slices.Clone(everyRoots)
	for _, f := range queue {
		seen[f] = true
	}
	for i := 0; i < len(queue); i++ {
		fn := queue[i]
		for _, e := range g.out(fn) {
			if seen[e.to] || !routegraph.Walkable(e.to) || !enters(fn, e) {
				continue
			}
			seen[e.to] = true
			queue = append(queue, e.to)
		}
	}
	all := a.model.all()
	for fn := range seen {
		if key, ok := a.keyOf(prog, fn); ok {
			a.every[key] = true
		}
		if path := pkgOf(fn); path != "" {
			a.packages[path] |= all
		}
	}

	if p.API != nil {
		byKey := map[string][]*ssa.Function{}
		for _, r := range routes {
			for _, full := range r.FullPatterns() {
				byKey[r.Method+" "+full] = append(byKey[r.Method+" "+full], r.Roots...)
			}
		}
		seeds := map[*ssa.Function]shardSet{}
		for i := range a.model.shards {
			bit := shardSet(1) << i
			keys, observed := roots[i]
			if !observed {
				for _, r := range routes {
					for _, f := range r.Roots {
						seeds[f] |= bit
					}
				}
				continue
			}
			for _, key := range keys {
				fns := byKey[key]
				if method, pattern, _ := strings.Cut(key, " "); method == "HEAD" && len(fns) == 0 {
					fns = byKey["GET "+pattern]
				}
				for _, f := range fns {
					seeds[f] |= bit
				}
			}
		}
		for fn, m := range g.propagate(seeds, nil) {
			if key, ok := a.keyOf(prog, fn); ok {
				a.routes[key] |= m
			}
			if path := pkgOf(fn); path != "" {
				a.packages[path] |= m
			}
		}
	}

	if testPkg != nil {
		a.walkHarness(g, p, testPkg, enters)
	}
	return nil
}

// keyedAndDecoder is every function of the keyed layer (request_keys.go) and of the request decoder
// (decode_v2.go, and decodeJSON and its kin), which every route's request can run.
func keyedAndDecoder(prog *ssa.Program, api *packages.Package) []*ssa.Function {
	sp := prog.Package(api.Types)
	if sp == nil {
		return nil
	}
	var out []*ssa.Function
	add := func(fn *ssa.Function) {
		if fn == nil || fn.Syntax() == nil {
			return
		}
		base := filepath.Base(prog.Fset.Position(fn.Syntax().Pos()).Filename)
		if base == "request_keys.go" || base == "decode_v2.go" || strings.HasPrefix(fn.Name(), "decodeJSON") {
			out = append(out, fn)
		}
	}
	for _, m := range sp.Members {
		switch m := m.(type) {
		case *ssa.Function:
			add(m)
		case *ssa.Type:
			for _, t := range []types.Type{m.Type(), types.NewPointer(m.Type())} {
				ms := prog.MethodSets.MethodSet(t)
				for i := range ms.Len() {
					if fn := prog.MethodValue(ms.At(i)); fn != nil && fn.Pkg == sp {
						add(fn)
					}
				}
			}
		}
	}
	return out
}

// walkHarness records what the harness's test binary runs, by shard. Each harness file is a shard's
// where every case it registers is a family or R4 case of named shards (registrations), and every
// shard's otherwise: the driver, the comparators, the builders the families share. The other tests
// of cmd/dispatch build into the same binary: their init functions, TestMain and package-level
// initializers run in every shard, and the rest only where a harness function calls them. From
// these seeds each function's shards pass to every function it calls or refers to, the module's
// among them, as the harness runs them in its own process.
func (a *sideAnalysis) walkHarness(g *graph, p *routegraph.Program, testPkg *packages.Package, enters func(*ssa.Function, edge) bool) {
	prog := p.SSA
	sp := prog.Package(testPkg.Types)
	if sp == nil {
		return
	}
	all := a.model.all()
	fileMask := map[string]shardSet{}
	for i, f := range testPkg.CompiledGoFiles {
		r, err := filepath.Rel(a.dir, f)
		if err != nil {
			continue
		}
		r = filepath.ToSlash(r)
		base := filepath.Base(r)
		switch {
		case harnessFileRE.MatchString(base):
			owners, owned := a.model.registrations(testPkg.TypesInfo, testPkg.Syntax[i])
			if !owned {
				owners = all
			}
			a.harnessOwners[r] = owners
			fileMask[r] = owners
		case strings.HasSuffix(base, "_test.go"):
			fileMask[r] = 0
		}
	}
	maskAt := func(pos token.Pos) (shardSet, bool) {
		r, _, ok := a.rel(prog.Fset, pos)
		if !ok {
			return 0, false
		}
		m, isTest := fileMask[r]
		if isTest && !harnessFileRE.MatchString(filepath.Base(r)) {
			m = all
		}
		return m, isTest
	}

	seeds := map[*ssa.Function]shardSet{}
	var visit func(fn *ssa.Function)
	visit = func(fn *ssa.Function) {
		if r, _, ok := a.rel(prog.Fset, fn.Pos()); ok {
			if base := filepath.Base(r); harnessFileRE.MatchString(base) {
				seeds[fn] |= fileMask[r]
			} else if strings.HasSuffix(base, "_test.go") && fn.Parent() == nil && (fn.Name() == "TestMain" || strings.HasPrefix(fn.Name(), "init#")) {
				seeds[fn] |= all
			}
		}
		for _, anon := range fn.AnonFuncs {
			visit(anon)
		}
	}
	for _, m := range sp.Members {
		switch m := m.(type) {
		case *ssa.Function:
			visit(m)
		case *ssa.Type:
			for _, t := range []types.Type{m.Type(), types.NewPointer(m.Type())} {
				ms := prog.MethodSets.MethodSet(t)
				for i := range ms.Len() {
					if fn := prog.MethodValue(ms.At(i)); fn != nil && fn.Pkg == sp {
						visit(fn)
					}
				}
			}
		}
	}
	// The package initializer runs the variables' initializers of every file, then each file's
	// init: an instruction of a test file's initializer seeds what it reaches by its file, an
	// imported package's initializer is every shard's, and the server's own files are the
	// server's, which every shard starts.
	if init := sp.Func("init"); init != nil {
		for _, anon := range init.AnonFuncs {
			if m, isTest := maskAt(anon.Pos()); isTest {
				seeds[anon] |= m
			}
		}
		for _, b := range init.Blocks {
			for _, instr := range b.Instrs {
				if call, ok := instr.(ssa.CallInstruction); ok {
					if callee := call.Common().StaticCallee(); callee != nil && callee.Pkg != sp && callee.Synthetic == "package initializer" {
						seeds[callee] |= all
						continue
					} else if callee != nil && callee.Pkg == sp && strings.HasPrefix(callee.Name(), "init#") {
						continue
					}
				}
				m, isTest := maskAt(instr.Pos())
				if !instr.Pos().IsValid() {
					m, isTest = all, true
				}
				if !isTest || m == 0 {
					continue
				}
				for _, e := range g.instrEdges(instr) {
					seeds[e.to] |= m
				}
			}
		}
	}
	for fn, m := range g.propagate(seeds, enters) {
		if key, ok := a.keyOf(prog, fn); ok {
			a.harness[key] |= m
		}
		if path := pkgOf(fn); path != "" {
			a.packages[path] |= m
		}
	}
	a.testDeclMasks(prog, testPkg)
}

// testDeclMasks records the shards of each package-level declaration of a test file of the
// harness's binary: a shared harness file's are every shard's, an owned one's its owners' and its
// readers'; another test file's init is every shard's, and its variables, constants and types are
// their readers' shards, every shard's for a variable whose initializer calls or holds a function.
// A reader is a function, by the shards that run it, or a package-level declaration, which is
// every shard's but in an owned harness file, which is its owners'.
func (a *sideAnalysis) testDeclMasks(prog *ssa.Program, testPkg *packages.Package) {
	all := a.model.all()
	info := testPkg.TypesInfo
	readers := map[types.Object]shardSet{}
	for i, f := range testPkg.Syntax {
		r, err := filepath.Rel(a.dir, testPkg.CompiledGoFiles[i])
		if err != nil {
			continue
		}
		r = filepath.ToSlash(r)
		for _, decl := range f.Decls {
			var m shardSet
			switch d := decl.(type) {
			case *ast.FuncDecl:
				_, line, _ := a.rel(prog.Fset, d.Pos())
				key := r + ":" + strconv.Itoa(line)
				m = a.harness[key] | a.routes[key]
				if a.every[key] {
					m = all
				}
			case *ast.GenDecl:
				m = all
				if owners, ok := a.harnessOwners[r]; ok {
					m = owners
				}
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok {
					if obj := info.Uses[id]; obj != nil && obj.Pkg() == testPkg.Types && obj.Parent() == testPkg.Types.Scope() {
						readers[obj] |= m
					}
				}
				return true
			})
		}
	}
	for i, f := range testPkg.Syntax {
		r, err := filepath.Rel(a.dir, testPkg.CompiledGoFiles[i])
		if err != nil {
			continue
		}
		r = filepath.ToSlash(r)
		if !strings.HasSuffix(r, "_test.go") {
			continue
		}
		owners, harness := a.harnessOwners[r]
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil && d.Name.Name == "init" {
					_, line, _ := a.rel(prog.Fset, d.Pos())
					m := all
					if harness {
						m = owners
					}
					a.testDecls[r+":"+strconv.Itoa(line)] = m
				}
			case *ast.GenDecl:
				var declMask shardSet
				for _, spec := range d.Specs {
					m := shardSet(0)
					if harness {
						m = owners
					}
					var names []*ast.Ident
					switch s := spec.(type) {
					case *ast.ValueSpec:
						names = s.Names
						if d.Tok == token.VAR && !harness && holdsCode(s.Values) {
							m = all
						}
					case *ast.TypeSpec:
						names = []*ast.Ident{s.Name}
					case *ast.ImportSpec:
						if s.Name != nil && (s.Name.Name == "_" || s.Name.Name == ".") {
							m = all
						}
					}
					for _, n := range names {
						if obj := info.Defs[n]; obj != nil {
							m |= readers[obj]
						}
					}
					_, line, _ := a.rel(prog.Fset, spec.Pos())
					a.testDecls[r+":"+strconv.Itoa(line)] = m
					declMask |= m
				}
				_, line, _ := a.rel(prog.Fset, d.Pos())
				a.testDecls[r+":"+strconv.Itoa(line)] |= declMask
			}
		}
	}
}

// holdsCode reports whether any of values calls a function or holds a function literal.
func holdsCode(values []ast.Expr) bool {
	found := false
	for _, v := range values {
		ast.Inspect(v, func(n ast.Node) bool {
			switch n.(type) {
			case *ast.CallExpr, *ast.FuncLit:
				found = true
			}
			return !found
		})
	}
	return found
}

// graph is a program's call graph, built as the walks ask for each function's edges. byName is the
// method of each module type, by its name, that a call on an interface can reach.
type graph struct {
	prog    *ssa.Program
	byName  map[string][]*types.Selection
	impls   map[*types.Func][]*ssa.Function
	methods typeutil.Map
	edges   map[*ssa.Function][]edge
}

func newGraph(prog *ssa.Program) *graph {
	g := &graph{prog: prog, byName: map[string][]*types.Selection{}, impls: map[*types.Func][]*ssa.Function{}, edges: map[*ssa.Function][]edge{}}
	var seen typeutil.Map
	add := func(t types.Type) {
		if seen.At(t) != nil {
			return
		}
		seen.Set(t, true)
		ms := prog.MethodSets.MethodSet(t)
		for i := range ms.Len() {
			sel := ms.At(i)
			g.byName[sel.Obj().Name()] = append(g.byName[sel.Obj().Name()], sel)
		}
	}
	for _, t := range routegraph.ModuleTypes(prog) {
		add(t)
	}
	// The instances of the module's generic types a program converts to an interface.
	for _, t := range prog.RuntimeTypes() {
		base := t
		if p, ok := t.(*types.Pointer); ok {
			base = p.Elem()
		}
		if named, ok := types.Unalias(base).(*types.Named); ok && named.Obj().Pkg() != nil &&
			strings.HasPrefix(named.Obj().Pkg().Path(), routegraph.ModulePath) && !types.IsInterface(named) {
			add(named)
			add(types.NewPointer(named))
		}
	}
	return g
}

// edge is a function another one reaches: by a call (call), or by naming it as a value.
type edge struct {
	to   *ssa.Function
	call bool
}

// out is each function fn reaches: each it calls, statically or on an interface (each method of a
// module type the call can reach), each it names as a value, its closures, and each exported
// method of a module type a value of which it converts to an interface, as the standard library
// calls a value's methods (String, MarshalJSON) through interfaces of its own or by reflection; an
// unexported method can be called through an interface of its own package alone, which the call
// on that interface reaches.
func (g *graph) out(fn *ssa.Function) []edge {
	if es, ok := g.edges[fn]; ok {
		return es
	}
	var es []edge
	for _, b := range fn.Blocks {
		for _, instr := range b.Instrs {
			es = append(es, g.instrEdges(instr)...)
		}
	}
	for _, anon := range fn.AnonFuncs {
		es = append(es, edge{anon, true})
	}
	g.edges[fn] = es
	return es
}

func (g *graph) instrEdges(instr ssa.Instruction) []edge {
	var es []edge
	if call, ok := instr.(ssa.CallInstruction); ok {
		c := call.Common()
		if callee := c.StaticCallee(); callee != nil {
			es = append(es, edge{callee, true})
		} else if c.IsInvoke() {
			for _, f := range g.implementations(c) {
				es = append(es, edge{f, true})
			}
		}
	}
	if mi, ok := instr.(*ssa.MakeInterface); ok {
		for _, f := range g.methodsOf(mi.X.Type()) {
			es = append(es, edge{f, false})
		}
	}
	for _, op := range instr.Operands(nil) {
		if op == nil || *op == nil {
			continue
		}
		if f, ok := (*op).(*ssa.Function); ok {
			es = append(es, edge{f, false})
		}
	}
	return es
}

// implementations is each method of a module type that a call on an interface method can reach:
// each method of that name and signature, of that package where its name is unexported, of a type
// whatever interface it satisfies, so that a call on any interface holding the method, the
// standard library's and an interface type the code spells in place among them, reaches it.
func (g *graph) implementations(c *ssa.CallCommon) []*ssa.Function {
	m := c.Method
	if fns, ok := g.impls[m]; ok {
		return fns
	}
	var fns []*ssa.Function
	for _, sel := range g.byName[m.Name()] {
		if !m.Exported() && sel.Obj().Pkg() != m.Pkg() || !types.Identical(sel.Obj().Type(), m.Type()) {
			continue
		}
		if f := g.prog.MethodValue(sel); f != nil {
			fns = append(fns, f)
		}
	}
	g.impls[m] = fns
	return fns
}

// methodsOf is each exported method of each module type a value of t holds: t itself, what it
// points to, its elements, keys and fields, to any depth.
func (g *graph) methodsOf(t types.Type) []*ssa.Function {
	if v := g.methods.At(t); v != nil {
		return v.([]*ssa.Function)
	}
	out := []*ssa.Function{}
	var seen typeutil.Map
	var visit func(t types.Type)
	visit = func(t types.Type) {
		if seen.At(t) != nil {
			return
		}
		seen.Set(t, true)
		switch u := t.(type) {
		case *types.Alias:
			visit(types.Unalias(u))
		case *types.Named:
			if pkg := u.Obj().Pkg(); pkg != nil && strings.HasPrefix(pkg.Path(), routegraph.ModulePath) && !types.IsInterface(u) {
				for _, mt := range []types.Type{u, types.NewPointer(u)} {
					ms := g.prog.MethodSets.MethodSet(mt)
					for i := range ms.Len() {
						if sel := ms.At(i); sel.Obj().Exported() {
							if f := g.prog.MethodValue(sel); f != nil {
								out = append(out, f)
							}
						}
					}
				}
			}
			visit(u.Underlying())
		case *types.Pointer:
			visit(u.Elem())
		case *types.Slice:
			visit(u.Elem())
		case *types.Array:
			visit(u.Elem())
		case *types.Map:
			visit(u.Key())
			visit(u.Elem())
		case *types.Chan:
			visit(u.Elem())
		case *types.Struct:
			for i := range u.NumFields() {
				visit(u.Field(i).Type())
			}
		}
	}
	visit(t)
	g.methods.Set(t, out)
	return out
}

// propagate is the shards of each function seeds reach: a function's shards pass to every function
// it reaches, through every edge enters accepts (every edge where enters is nil).
func (g *graph) propagate(seeds map[*ssa.Function]shardSet, enters func(*ssa.Function, edge) bool) map[*ssa.Function]shardSet {
	mask := map[*ssa.Function]shardSet{}
	var queue []*ssa.Function
	push := func(fn *ssa.Function, m shardSet) {
		if !routegraph.Walkable(fn) {
			return
		}
		if old := mask[fn]; old|m != old {
			mask[fn] = old | m
			queue = append(queue, fn)
		}
	}
	for fn, m := range seeds {
		push(fn, m)
	}
	for len(queue) > 0 {
		fn := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		m := mask[fn]
		for _, e := range g.out(fn) {
			if enters == nil || enters(fn, e) {
				push(e.to, m)
			}
		}
	}
	return mask
}
