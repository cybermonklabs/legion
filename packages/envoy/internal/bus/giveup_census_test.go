package bus

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var censusGiveUps = map[string]map[string]bool{
	"internal/bus":     {"Bounded": true, "BoundedOn": true, "BoundedOnConnection": true},
	"internal/cistore": {"kvCall": true},
}

var censusLegacyWrites = map[string]bool{
	"Put": true, "PutString": true, "Create": true, "Update": true, "Delete": true, "Purge": true,
}

var censusContextWrites = map[string]bool{
	"CreateWithin": true, "UpdateWithin": true, "PutWithin": true, "DeleteWithin": true,
	"DeleteAt": true, "DeleteAtRead": true,
}

// Every bucket write that a caller can give up on passes that caller's context to the write, so
// none of it is sent after the caller gave up, while the lag of a deadline's timer stays under
// 100 ms (writtenWithin). Bounded, BoundedOn, BoundedOnConnection and cistore's kvCall leave their
// call running when their context ends, so a write inside one sent through a handle given no
// context runs on to its own wait, sent again for the whole of it, and can land after the caller's
// next write: a session's registration after its delete, or a spent-proof record after the 503
// that gave the request's proof back.
//
// The census reads every non-test Go file under the module's root (testdata, vendor and
// node_modules left out): under Bazel its runfiles hold go_tree, which leaves out a nested module
// such as infra, and a plain go test run reads that module's files too. Every function or method
// with a context.Context parameter is checked for legacy bus.KeyValue writes, including writes
// through its fields and returned handles.
// No such direct write is allowlisted. It also finds each function literal passed to a give-up
// call (censusGiveUps), and first reads how the context the call is given is made
// (contextOrigin), inside the function the call stands in. That context is its caller's
// (originCallerBound) when it is a context.Context parameter of that function, or of a function
// literal holding the call that the function hands on to be called elsewhere (a literal the
// function calls itself, or through a local, is read with the contexts it is called with), or a
// context made from one that still ends when it ends: package context's WithCancel, WithTimeout,
// WithDeadline, their Cause forms and WithValue, and the WithTimeout, WithTimeoutCause and
// WithDeadline of internal/clock's Clock, Timeouts and Bounded, through locals, = and := (ctx,
// cancel := context.WithTimeout(ctx, d) reads the parameter), a function literal a local is
// declared with, and a function or method of the module whose every return makes it so. A context
// made from context.Background() or context.TODO() under any bound (originRoot), one
// context.WithoutCancel detached with no timeout or deadline set after it
// (originDetachedUnbounded), and one the census cannot trace (originUnknown), as a variable whose
// address is taken, are not, and every write the call's literal judges bound is reported under
// that kind instead. A context detached and then bounded (originDetachedBounded), as the broker's
// proof release outlives the request on purpose so a retry can reuse the proof, is logged and
// counted apart, neither bound nor reported. Inside the literal:
//
//   - a call of Put, PutString, Create, Update, Delete or Purge is a write through a handle given
//     no context. One whose first argument is the call's context is a jetstream handle's, which
//     takes its context first, and is bound: kvchunk's PurgeMarkers purges a stream subject so.
//   - a call of CreateWithin, UpdateWithin, PutWithin, DeleteWithin, DeleteAt or DeleteAtRead,
//     the writes of bus.KeyValue that take a context first, is bound when that context is the
//     call's (the variable it names, not another of that name declared inside the literal:
//     siteContext), and is given another context than its caller's otherwise. DeleteAt and
//     DeleteAtRead count by that argument because each of their deletes goes through DeleteWithin
//     under it (TestEveryDeleteOfDeleteAtAndDeleteAtReadGoesUnderItsCallersContext).
//   - a call of a parameter of the function the literal is declared in, as kvchunk.Write's
//     head(ctx, value), is read at every call of that function in the module's non-test files:
//     a function by its name in its own package and by pkg.Name in a package that imports it, a
//     method by its name in its own package. The argument at that parameter's position is the
//     function called: a function literal, a local declared with one, or a function of the
//     module it names. An argument that is itself a parameter of the function its call is in, as
//     session's writeRecord hands kvchunk.Write its own head, is read at that function's calls in
//     turn: so the literals of session's known.go and known_principal.go are read, beside store's
//     interest_chunks.go's.
//   - a call x.f(…) of a field f of function type of a struct type T declared in the module, x a
//     parameter or a local of type T or *T, as w.send(ctx, at) with w a roleClaimWrite, is read
//     at each composite literal of T (T{…}, &T{…}) that sets f by its key, in the non-test files
//     of T's package and, where T is exported, of each package that imports it: each value is
//     read as a parameter's argument is (the literals of store's role_release.go and
//     role_renewal.go).
//   - any other call that passes an argument is followed one call deep, to a function or method
//     declared in a non-test file of the module: by its name in the literal's own package, by
//     pkg.Name in another package of the module (kvchunk.Write), and a method call
//     (r.readForStop(ctx, kv, …)) to each method of that name declared in the literal's package.
//     The census reads the callee's writes on its parameters as above, and a write there that
//     takes a context is bound when that context is the parameter the call passed the caller's
//     context to. A call in the callee of one of its parameters, or of a function field, is read
//     as in the literal. A callee it cannot resolve (an interface method, a function value
//     neither rule above reads, a function of another module) is logged by file and line
//     ("cannot follow"), and so is a give-up call whose function is no literal; neither is ever
//     counted as bound.
//
// A function read for a parameter or a field is judged whole: every write in it, whatever handle
// it goes through, as in the literal, and a write that takes a context is bound when that context
// is the function's parameter at the position the call passed the caller's context to (for
// head(ctx, value), the literal's first parameter). Each such function is read once for its call,
// at any number of call sites or literals, and no call inside it is followed. A value the census
// cannot resolve (a method value or another value's field, a variable neither a parameter of its
// function declaration nor declared with a function literal, a literal of T that sets its fields
// by position), a parameter no call hands a value and a field no literal sets are logged by file
// and line ("cannot follow"), and never counted as bound.
//
// It logs each bound write, each write given a context detached and bounded after, and each call
// it cannot follow, then reports each write given no context, another context than its caller's,
// or a context that does not end with its caller's (naming its kind), by file and line, and only
// then its three guards: it fails when it read no such literal, no bound write or no function with
// a context.Context parameter, since a census that enumerated nothing has passed nothing.
//
// Not proven:
//
//   - a context made above the function the give-up call stands in: a parameter of that function
//     is its caller's whatever its callers pass, so a context made from context.Background() a
//     call or more above it is read as its caller's, and so is a lifecycle root a loop or a store
//     owns (KnownSessions.untilStopped, the listener's loop contexts) or a callback's own bounded
//     context; and the parameter of a function literal handed to another function is read as its
//     caller's whatever that function calls it with, even a context.Background() the same
//     declaration hands it beside the literal; contextOrigin reads the making of the call's
//     context in its own declaration alone;
//   - a parameter assigned again in a callee or a function read for a parameter or a field: a
//     write there is judged by the parameter it names, so a callee that assigns that parameter
//     before the write is read as bound; and a function value is read where it is declared or a
//     literal sets it, so a local assigned another function later, or a field set after its
//     literal, is not read;
//   - a clock method's contract: a method of internal/clock's interfaces is taken to end with the
//     context it is given, as Clock says, whatever implementation the value holds;
//   - a handle passed deeper than one call: a callee's own calls are not followed, but for those
//     of its parameters and function fields, nor are the calls inside a function read for one,
//     nor the writes a callee makes through anything but its parameters (its receiver, a handle
//     it reads from a field). A method call is followed by its name alone, whatever its
//     receiver's type, and a function's calls are found by its name, a method's in its own
//     package alone, so a function called through a value of its own (f := kvchunk.Write)
//     hands its parameters values the census does not read.
func TestEveryGivenUpBucketWritePassesItsCallersContext(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..")
	census, err := readCensus(root)
	if err != nil {
		t.Fatalf("read the module's Go files under %s: %v", root, err)
	}
	for _, site := range census.bound {
		t.Log(site)
	}
	for _, site := range census.detached {
		t.Log(site)
	}
	for _, site := range census.unfollowed {
		t.Log(site)
	}
	t.Logf("%d Go files, %d context-bearing functions, %d function literals passed to a give-up call, %d bucket writes given their caller's context, %d given it detached on purpose and bounded after, %d given none or another, %d calls not followed",
		census.files, census.contextFunctions, census.literals, len(census.bound), len(census.detached), len(census.unbound), len(census.unfollowed))
	for _, site := range census.unbound {
		t.Error(site)
	}
	if census.literals == 0 {
		t.Errorf("UNKNOWN: the census read no function literal passed to a give-up call under %s; it enumerated nothing, so it shows nothing", root)
	}
	if len(census.bound) == 0 {
		t.Errorf("UNKNOWN: the census read no bucket write given its caller's context under %s; it recognised none, so it shows nothing", root)
	}
	if census.contextFunctions == 0 {
		t.Errorf("UNKNOWN: the census read no function with a context.Context parameter under %s", root)
	}
}

type censusModule struct {
	root      string
	path      string
	fset      *token.FileSet
	packages  map[string]*censusPackage
	importers map[string][]string
	parsed    map[string]*ast.File

	files, literals, contextFunctions    int
	bound, detached, unbound, unfollowed []string
}

type censusPackage struct {
	name           string
	files          []string
	funcs, methods map[string][]string
	types          map[string]bool
	fields         map[string]map[string]bool
}

type censusScope struct {
	fn      *ast.FuncDecl
	dir     string
	imports map[string]string
}

type censusSite struct {
	censusScope
	giveUp  string
	context ast.Expr
	origin  censusContextOrigin
}

type censusValue struct {
	site    censusSite
	via     string
	call    *ast.CallExpr
	callers func(ast.Expr) bool
	read    map[ast.Node]bool
	passed  map[censusParam]bool
}

type censusParam struct {
	fn token.Pos
	at int
}

func readCensus(root string) (*censusModule, error) {
	c := &censusModule{root: root, fset: token.NewFileSet(), packages: map[string]*censusPackage{}, importers: map[string][]string{}, parsed: map[string]*ast.File{}}
	mod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return nil, err
	}
	for line := range strings.Lines(string(mod)) {
		if path, ok := strings.CutPrefix(strings.TrimSpace(line), "module "); ok {
			c.path = strings.Trim(strings.TrimSpace(path), `"`)
			break
		}
	}
	if c.path == "" {
		return nil, fmt.Errorf("%s declares no module path", filepath.Join(root, "go.mod"))
	}
	var sites []string
	var contextual []string
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "testdata", "vendor", "node_modules":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		c.files++
		c.index(path, file)
		for _, spec := range file.Imports {
			if imported, err := strconv.Unquote(spec.Path.Value); err == nil && imported == "context" {
				contextual = append(contextual, path)
				break
			}
		}
		if censusMayGiveUp(file) {
			sites = append(sites, path)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, path := range sites {
		if err := c.readSites(path); err != nil {
			return nil, err
		}
	}
	for _, path := range contextual {
		file, err := c.file(path)
		if err != nil {
			return nil, err
		}
		c.readContextWrites(path, file)
	}
	return c, nil
}

func (c *censusModule) index(path string, file *ast.File) {
	dir := c.dirOf(path)
	p := c.packages[dir]
	if p == nil {
		p = &censusPackage{name: file.Name.Name, funcs: map[string][]string{}, methods: map[string][]string{}, types: map[string]bool{}, fields: map[string]map[string]bool{}}
		c.packages[dir] = p
	}
	if p.name == "main" {
		p.name = file.Name.Name
	}
	p.files = append(p.files, path)
	for _, spec := range file.Imports {
		if imported, err := strconv.Unquote(spec.Path.Value); err == nil {
			if _, in := c.moduleDir(imported); in {
				c.importers[imported] = append(c.importers[imported], path)
			}
		}
	}
	for _, decl := range file.Decls {
		switch decl := decl.(type) {
		case *ast.FuncDecl:
			declared := p.funcs
			if decl.Recv != nil {
				declared = p.methods
			}
			if files := declared[decl.Name.Name]; len(files) == 0 || files[len(files)-1] != path {
				declared[decl.Name.Name] = append(files, path)
			}
		case *ast.GenDecl:
			for _, spec := range decl.Specs {
				spec, ok := spec.(*ast.TypeSpec)
				if !ok {
					continue
				}
				p.types[spec.Name.Name] = true
				if fields, ok := spec.Type.(*ast.StructType); ok {
					for _, field := range fields.Fields.List {
						if _, ok := field.Type.(*ast.FuncType); !ok {
							continue
						}
						for _, name := range field.Names {
							if p.fields[spec.Name.Name] == nil {
								p.fields[spec.Name.Name] = map[string]bool{}
							}
							p.fields[spec.Name.Name][name.Name] = true
						}
					}
				}
			}
		}
	}
}

func censusMayGiveUp(file *ast.File) bool {
	found := false
	ast.Inspect(file, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			name := ""
			switch f := censusCallee(call.Fun).(type) {
			case *ast.Ident:
				name = f.Name
			case *ast.SelectorExpr:
				name = f.Sel.Name
			}
			for _, names := range censusGiveUps {
				found = found || names[name]
			}
		}
		return !found
	})
	return found
}

func (c *censusModule) readSites(path string) error {
	file, err := c.file(path)
	if err != nil {
		return err
	}
	dir := c.dirOf(path)
	imports := c.importsOf(file)
	censusInspect(file, func(n ast.Node, fn *ast.FuncDecl) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		giveUp := c.giveUpName(dir, imports, call)
		if giveUp == "" || len(call.Args) < 2 {
			return true
		}
		site := censusSite{censusScope: censusScope{fn: fn, dir: dir, imports: imports}, giveUp: giveUp, context: call.Args[0]}
		site.origin = c.contextOrigin(site.censusScope, call.Args[0], call.Pos())
		given := call.Args[len(call.Args)-1]
		lit, ok := given.(*ast.FuncLit)
		if !ok {
			c.unfollow(site, "", call, given, "its function is no literal")
			return true
		}
		if inside := c.contextOrigin(site.censusScope, call.Args[0], lit.Body.Lbrace); censusOriginRank[inside.kind] > censusOriginRank[site.origin.kind] {
			site.origin = inside
		}
		c.literals++
		c.readLiteral(site, lit)
		return true
	})
	return nil
}

func (c *censusModule) readContextWrites(path string, file *ast.File) {
	in := censusScope{dir: c.dirOf(path), imports: c.importsOf(file)}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		hasContext := false
		for _, field := range fn.Type.Params.List {
			pkg, name := c.namedType(in, field.Type)
			hasContext = hasContext || pkg == "context" && name == "Context"
		}
		if !hasContext {
			continue
		}
		c.contextFunctions++
		in.fn = fn
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := censusWrite(call, in.imports)
			if !ok || !censusLegacyWrites[sel.Sel.Name] {
				return true
			}
			pkg, name := c.expressionType(in, sel.X, map[ast.Node]bool{})
			if pkg == c.importPath("internal/bus") && name == "KeyValue" {
				c.unbound = append(c.unbound, c.at(call)+": "+c.text(sel)+" inside context-bearing "+fn.Name.Name+", through a handle given no context")
			}
			return true
		})
	}
}

func (c *censusModule) giveUpName(dir string, imports map[string]string, call *ast.CallExpr) string {
	switch f := censusCallee(call.Fun).(type) {
	case *ast.Ident:
		if censusGiveUps[dir][f.Name] && (f.Obj == nil || f.Obj.Kind == ast.Fun) {
			return f.Name
		}
	case *ast.SelectorExpr:
		if path, ok := censusPackagePath(f.X, imports); ok {
			if declared, in := c.moduleDir(path); in && censusGiveUps[declared][f.Sel.Name] {
				return c.text(f)
			}
		}
	}
	return ""
}

func (c *censusModule) readLiteral(site censusSite, lit *ast.FuncLit) {
	callers := c.siteContext(site)
	ast.Inspect(lit.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if c.giveUpName(site.dir, site.imports, call) != "" {
			return false
		}
		if sel, ok := censusWrite(call, site.imports); ok {
			c.judge(site, "", call, sel, callers)
			return true
		}
		c.follow(site, call, callers)
		return true
	})
}

func (c *censusModule) siteContext(site censusSite) func(ast.Expr) bool {
	names := func(x ast.Expr) []*ast.Object {
		var objects []*ast.Object
		ast.Inspect(x, func(n ast.Node) bool {
			if ident, ok := n.(*ast.Ident); ok {
				objects = append(objects, ident.Obj)
			}
			return true
		})
		return objects
	}
	text, given := c.text(site.context), names(site.context)
	return func(arg ast.Expr) bool { return c.text(arg) == text && slices.Equal(names(arg), given) }
}

func (c *censusModule) judge(site censusSite, via string, call *ast.CallExpr, sel *ast.SelectorExpr, callers func(ast.Expr) bool) {
	where := c.at(call) + ": " + c.text(sel.X) + "." + sel.Sel.Name + " inside " + via + site.giveUp
	switch {
	case len(call.Args) > 0 && callers(call.Args[0]):
		switch origin := site.origin; origin.kind {
		case originCallerBound:
			c.bound = append(c.bound, where+", given its caller's context")
		case originDetachedBounded:
			c.detached = append(c.detached, where+", given its caller's context detached on purpose and bounded after ("+origin.kind.String()+"): "+origin.reason)
		default:
			c.unbound = append(c.unbound, where+", given a context that does not end with its caller's ("+origin.kind.String()+"): "+origin.reason)
		}
	case censusContextWrites[sel.Sel.Name]:
		c.unbound = append(c.unbound, where+", given another context than its caller's")
	default:
		c.unbound = append(c.unbound, where+", through a handle given no context")
	}
}

func (c *censusModule) follow(site censusSite, call *ast.CallExpr, callers func(ast.Expr) bool) {
	fun := censusCallee(call.Fun)
	switch f := fun.(type) {
	case *ast.Ident:
		if f.Obj != nil && f.Obj.Kind == ast.Var {
			if !c.followValue(site, site.censusScope, "", call, callers) {
				c.unfollow(site, "", call, fun, "a function value, no parameter of the function declaration the literal is in")
			}
			return
		}
		if len(call.Args) == 0 || f.Obj != nil && f.Obj.Kind == ast.Typ {
			return
		}
		p := c.packages[site.dir]
		switch {
		case len(p.funcs[f.Name]) > 0:
			c.readCallees(site, call, p.funcs[f.Name], f.Name, false)
		case p.types[f.Name], f.Obj == nil && types.Universe.Lookup(f.Name) != nil:
		default:
			c.unfollow(site, "", call, fun, "no function "+f.Name+" is declared in package "+site.dir+": a function value")
		}
	case *ast.SelectorExpr:
		if c.followValue(site, site.censusScope, "", call, callers) || len(call.Args) == 0 {
			return
		}
		if path, ok := censusPackagePath(f.X, site.imports); ok {
			dir, in := c.moduleDir(path)
			p := c.packages[dir]
			switch {
			case !in:
				c.unfollow(site, "", call, fun, "a function of another module, "+path)
			case p == nil:
				c.unfollow(site, "", call, fun, "package "+path+" holds no non-test file the census read")
			case len(p.funcs[f.Sel.Name]) > 0:
				c.readCallees(site, call, p.funcs[f.Sel.Name], f.Sel.Name, false)
			case p.types[f.Sel.Name]:
			default:
				c.unfollow(site, "", call, fun, "no function "+f.Sel.Name+" is declared in package "+dir+": a function value")
			}
			return
		}
		if files := c.packages[site.dir].methods[f.Sel.Name]; len(files) > 0 {
			c.readCallees(site, call, files, f.Sel.Name, true)
			return
		}
		c.unfollow(site, "", call, fun, "no method "+f.Sel.Name+" is declared in package "+site.dir+": an interface method, a function value or another package's method")
	case *ast.FuncLit, *ast.ArrayType, *ast.MapType, *ast.ChanType, *ast.FuncType, *ast.InterfaceType, *ast.StructType, *ast.StarExpr:
	default:
		if len(call.Args) > 0 {
			c.unfollow(site, "", call, fun, "a function value")
		}
	}
}

func (c *censusModule) readCallees(site censusSite, call *ast.CallExpr, files []string, name string, method bool) {
	via := c.text(censusCallee(call.Fun)) + " (called at " + c.at(call) + ") inside "
	for _, path := range files {
		file, err := c.file(path)
		if err != nil {
			c.unfollow(site, "", call, call.Fun, "read "+path+": "+err.Error())
			continue
		}
		imports := c.importsOf(file)
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != name || (fn.Recv != nil) != method {
				continue
			}
			if fn.Body == nil {
				c.unfollow(site, "", call, call.Fun, "it is declared with no body, at "+c.at(fn))
				continue
			}
			params, contexts := censusParams(fn.Type, call, c.siteContext(site))
			callers := func(arg ast.Expr) bool {
				ident, ok := arg.(*ast.Ident)
				return ok && ident.Obj != nil && contexts[ident.Obj]
			}
			in := censusScope{fn: fn, dir: c.dirOf(path), imports: imports}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				write, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := censusWrite(write, imports)
				if !ok {
					c.followValue(site, in, via, write, callers)
					return true
				}
				if root := censusRoot(sel.X); root == nil || root.Obj == nil || !params[root.Obj] {
					return true
				}
				c.judge(site, via, write, sel, callers)
				return true
			})
		}
	}
}

func (c *censusModule) followValue(site censusSite, in censusScope, via string, call *ast.CallExpr, callers func(ast.Expr) bool) bool {
	value := func() *censusValue {
		return &censusValue{site: site, via: via, call: call, callers: callers, read: map[ast.Node]bool{}, passed: map[censusParam]bool{}}
	}
	switch f := censusCallee(call.Fun).(type) {
	case *ast.Ident:
		at, ok := censusParamAt(in.fn, f)
		if !ok {
			return false
		}
		c.passedTo(value(), in.fn, in.dir, at)
		return true
	case *ast.SelectorExpr:
		x, ok := f.X.(*ast.Ident)
		if !ok {
			return false
		}
		dir, name, ok := c.structOf(in, x)
		if !ok || !c.packages[dir].fields[name][f.Sel.Name] {
			return false
		}
		c.setIn(value(), dir, name, f.Sel.Name)
		return true
	}
	return false
}

func (c *censusModule) passedTo(v *censusValue, fn *ast.FuncDecl, dir string, at int) {
	param := censusParam{fn: fn.Pos(), at: at}
	if v.passed[param] {
		return
	}
	v.passed[param] = true
	calls := 0
	err := c.callsOf(fn, dir, func(in censusScope, call *ast.CallExpr) {
		calls++
		if at >= len(call.Args) {
			c.unfollowValue(v, "the call of "+fn.Name.Name+" at "+c.at(call)+" hands it no argument at its position "+strconv.Itoa(at))
			return
		}
		c.given(v, in, call.Args[at], call)
	})
	if err != nil {
		c.unfollowValue(v, "read the calls of "+fn.Name.Name+": "+err.Error())
	}
	if calls == 0 {
		c.unfollowValue(v, "no call of "+fn.Name.Name+", declared at "+c.at(fn)+", in the module's non-test files hands it a value")
	}
}

func (c *censusModule) setIn(v *censusValue, dir, name, field string) {
	set := 0
	err := c.eachFile(dir, name, token.IsExported(name), func(path string, file *ast.File) {
		in := censusScope{dir: c.dirOf(path), imports: c.importsOf(file)}
		censusInspect(file, func(n ast.Node, fn *ast.FuncDecl) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok || !c.namesType(in, lit.Type, dir, name) {
				return true
			}
			in.fn = fn
			for _, elt := range lit.Elts {
				value, ok := elt.(*ast.KeyValueExpr)
				if !ok {
					c.unfollowValue(v, "the literal of "+name+" at "+c.at(lit)+" sets its fields by position")
					break
				}
				if key, ok := value.Key.(*ast.Ident); ok && key.Name == field {
					set++
					c.given(v, in, value.Value, value)
				}
			}
			return true
		})
	})
	if err != nil {
		c.unfollowValue(v, "read the literals of "+name+": "+err.Error())
	}
	if set == 0 {
		c.unfollowValue(v, "no composite literal of "+name+" in the module's non-test files sets "+field)
	}
}

func (c *censusModule) given(v *censusValue, in censusScope, value ast.Expr, at ast.Node) {
	what := "no function literal or function of the module"
	switch x := censusCallee(value).(type) {
	case *ast.FuncLit:
		c.readValue(v, at, x.Type, x.Body, in.dir, in.imports)
		return
	case *ast.Ident:
		switch {
		case x.Obj != nil && x.Obj.Kind == ast.Var:
			if param, ok := censusParamAt(in.fn, x); ok {
				c.passedTo(v, in.fn, in.dir, param)
				return
			}
			if _, declared := censusDeclared(x); declared != nil {
				if lit, ok := censusCallee(declared).(*ast.FuncLit); ok {
					c.readValue(v, at, lit.Type, lit.Body, in.dir, in.imports)
					return
				}
			}
			what = "a variable neither a parameter of its function declaration nor declared with a function literal"
		case x.Obj == nil && x.Name == "nil":
			return
		case x.Obj == nil || x.Obj.Kind == ast.Fun:
			c.givenFunc(v, at, in.dir, x.Name)
			return
		}
	case *ast.SelectorExpr:
		path, ok := censusPackagePath(x.X, in.imports)
		if !ok {
			what = "a method value or a field"
			break
		}
		if dir, mod := c.moduleDir(path); mod {
			c.givenFunc(v, at, dir, x.Sel.Name)
			return
		}
		what = "a function of another module, " + path
	}
	c.unfollowValue(v, "the value given at "+c.at(at)+", "+c.text(value)+", is "+what)
}

func (c *censusModule) givenFunc(v *censusValue, at ast.Node, dir, name string) {
	p := c.packages[dir]
	if p == nil || len(p.funcs[name]) == 0 {
		c.unfollowValue(v, "the value given at "+c.at(at)+", "+name+", is no function declared in package "+dir)
		return
	}
	for _, path := range p.funcs[name] {
		file, err := c.file(path)
		if err != nil {
			c.unfollowValue(v, "read "+path+": "+err.Error())
			continue
		}
		imports := c.importsOf(file)
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == name {
				c.readValue(v, at, fn.Type, fn.Body, dir, imports)
			}
		}
	}
}

func (c *censusModule) readValue(v *censusValue, at ast.Node, typ *ast.FuncType, body *ast.BlockStmt, dir string, imports map[string]string) {
	if body == nil {
		c.unfollowValue(v, "the function given at "+c.at(at)+" is declared with no body")
		return
	}
	if v.read[body] {
		return
	}
	v.read[body] = true
	_, contexts := censusParams(typ, v.call, v.callers)
	via := c.text(censusCallee(v.call.Fun)) + " (called at " + c.at(v.call) + ", given at " + c.at(at) + ") inside " + v.via
	ast.Inspect(body, func(n ast.Node) bool {
		write, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if c.giveUpName(dir, imports, write) != "" {
			return false
		}
		if sel, ok := censusWrite(write, imports); ok {
			c.judge(v.site, via, write, sel, func(arg ast.Expr) bool {
				ident, ok := arg.(*ast.Ident)
				return ok && ident.Obj != nil && contexts[ident.Obj]
			})
		}
		return true
	})
}

func (c *censusModule) callsOf(fn *ast.FuncDecl, dir string, each func(censusScope, *ast.CallExpr)) error {
	name := fn.Name.Name
	return c.eachFile(dir, name, fn.Recv == nil && token.IsExported(name), func(path string, file *ast.File) {
		in := censusScope{dir: c.dirOf(path), imports: c.importsOf(file)}
		censusInspect(file, func(n ast.Node, encl *ast.FuncDecl) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			calls := false
			switch f := censusCallee(call.Fun).(type) {
			case *ast.Ident:
				calls = fn.Recv == nil && in.dir == dir && f.Name == name && (f.Obj == nil || f.Obj.Kind == ast.Fun)
			case *ast.SelectorExpr:
				path, pkg := censusPackagePath(f.X, in.imports)
				declared, mod := c.moduleDir(path)
				calls = f.Sel.Name == name && (fn.Recv == nil && pkg && mod && declared == dir || fn.Recv != nil && !pkg && in.dir == dir)
			}
			if calls {
				in.fn = encl
				each(in, call)
			}
			return true
		})
	})
}

func (c *censusModule) eachFile(dir, name string, wide bool, each func(path string, file *ast.File)) error {
	p := c.packages[dir]
	if p == nil {
		return nil
	}
	paths := p.files
	if wide {
		paths = append(paths[:len(paths):len(paths)], c.importers[c.importPath(dir)]...)
	}
	for _, path := range paths {
		file, err := c.mentioning(path, name)
		if err != nil {
			return err
		}
		if file != nil {
			each(path, file)
		}
	}
	return nil
}

func (c *censusModule) structOf(in censusScope, x *ast.Ident) (string, string, bool) {
	typ, value := censusDeclared(x)
	if typ == nil {
		typ = censusLiteralType(value)
	}
	if star, ok := typ.(*ast.StarExpr); ok {
		typ = star.X
	}
	dir, name := in.dir, ""
	switch t := censusCallee(typ).(type) {
	case *ast.Ident:
		name = t.Name
	case *ast.SelectorExpr:
		path, ok := censusPackagePath(t.X, in.imports)
		if !ok {
			return "", "", false
		}
		if dir, ok = c.moduleDir(path); !ok {
			return "", "", false
		}
		name = t.Sel.Name
	default:
		return "", "", false
	}
	p := c.packages[dir]
	return dir, name, p != nil && p.fields[name] != nil
}

func (c *censusModule) namesType(in censusScope, t ast.Expr, dir, name string) bool {
	switch t := censusCallee(t).(type) {
	case *ast.Ident:
		return in.dir == dir && t.Name == name && (t.Obj == nil || t.Obj.Kind == ast.Typ)
	case *ast.SelectorExpr:
		path, ok := censusPackagePath(t.X, in.imports)
		declared, mod := c.moduleDir(path)
		return ok && mod && declared == dir && t.Sel.Name == name
	}
	return false
}

func (c *censusModule) unfollow(site censusSite, via string, call *ast.CallExpr, fun ast.Expr, why string) {
	c.unfollowed = append(c.unfollowed, c.at(call)+": cannot follow "+c.text(fun)+" inside "+via+site.giveUp+": "+why)
}

func (c *censusModule) unfollowValue(v *censusValue, why string) {
	c.unfollow(v.site, v.via, v.call, censusCallee(v.call.Fun), why)
}

func censusParams(typ *ast.FuncType, call *ast.CallExpr, callers func(ast.Expr) bool) (params, contexts map[*ast.Object]bool) {
	var names []*ast.Ident
	variadic := false
	for _, field := range typ.Params.List {
		_, variadic = field.Type.(*ast.Ellipsis)
		if len(field.Names) == 0 {
			names = append(names, nil)
		}
		names = append(names, field.Names...)
	}
	params, contexts = map[*ast.Object]bool{}, map[*ast.Object]bool{}
	for _, name := range names {
		if name != nil && name.Obj != nil {
			params[name.Obj] = true
		}
	}
	for i, arg := range call.Args {
		at := i
		if at >= len(names) {
			if !variadic {
				break
			}
			at = len(names) - 1
		}
		if names[at] != nil && names[at].Obj != nil && callers(arg) {
			contexts[names[at].Obj] = true
		}
	}
	return params, contexts
}

func censusWrite(call *ast.CallExpr, imports map[string]string) (*ast.SelectorExpr, bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || !censusLegacyWrites[sel.Sel.Name] && !censusContextWrites[sel.Sel.Name] {
		return nil, false
	}
	if _, pkg := censusPackagePath(sel.X, imports); pkg {
		return nil, false
	}
	return sel, true
}

func censusPackagePath(x ast.Expr, imports map[string]string) (string, bool) {
	ident, ok := x.(*ast.Ident)
	if !ok || ident.Obj != nil {
		return "", false
	}
	path, ok := imports[ident.Name]
	return path, ok
}

func censusCallee(fun ast.Expr) ast.Expr {
	for {
		switch f := fun.(type) {
		case *ast.ParenExpr:
			fun = f.X
		case *ast.IndexExpr:
			fun = f.X
		case *ast.IndexListExpr:
			fun = f.X
		default:
			return fun
		}
	}
}

func censusRoot(x ast.Expr) *ast.Ident {
	for {
		switch e := x.(type) {
		case *ast.Ident:
			return e
		case *ast.SelectorExpr:
			x = e.X
		case *ast.CallExpr:
			x = e.Fun
		case *ast.IndexExpr:
			x = e.X
		case *ast.IndexListExpr:
			x = e.X
		case *ast.ParenExpr:
			x = e.X
		case *ast.StarExpr:
			x = e.X
		default:
			return nil
		}
	}
}

func censusInspect(file *ast.File, each func(n ast.Node, fn *ast.FuncDecl) bool) {
	for _, decl := range file.Decls {
		fn, _ := decl.(*ast.FuncDecl)
		ast.Inspect(decl, func(n ast.Node) bool { return each(n, fn) })
	}
}

func censusParamAt(fn *ast.FuncDecl, x *ast.Ident) (int, bool) {
	if fn == nil || x.Obj == nil {
		return 0, false
	}
	at := 0
	for _, field := range fn.Type.Params.List {
		if len(field.Names) == 0 {
			at++
			continue
		}
		for _, name := range field.Names {
			if name.Obj == x.Obj {
				_, variadic := field.Type.(*ast.Ellipsis)
				return at, !variadic
			}
			at++
		}
	}
	return 0, false
}

func censusDeclared(x *ast.Ident) (typ, value ast.Expr) {
	if x.Obj == nil || x.Obj.Kind != ast.Var {
		return nil, nil
	}
	switch decl := x.Obj.Decl.(type) {
	case *ast.Field:
		return decl.Type, nil
	case *ast.ValueSpec:
		for i, name := range decl.Names {
			if name.Obj == x.Obj && i < len(decl.Values) {
				return decl.Type, decl.Values[i]
			}
		}
		return decl.Type, nil
	case *ast.AssignStmt:
		if len(decl.Lhs) == len(decl.Rhs) {
			for i, lhs := range decl.Lhs {
				if name, ok := lhs.(*ast.Ident); ok && name.Obj == x.Obj {
					return nil, decl.Rhs[i]
				}
			}
		}
	}
	return nil, nil
}

func censusLiteralType(value ast.Expr) ast.Expr {
	if ref, ok := value.(*ast.UnaryExpr); ok && ref.Op == token.AND {
		value = ref.X
	}
	if lit, ok := value.(*ast.CompositeLit); ok {
		return lit.Type
	}
	return nil
}

func (c *censusModule) importsOf(file *ast.File) map[string]string {
	names := map[string]string{}
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		var name string
		if spec.Name != nil {
			name = spec.Name.Name
		} else if dir, in := c.moduleDir(path); in && c.packages[dir] != nil {
			name = c.packages[dir].name
		} else {
			elements := strings.Split(path, "/")
			name = elements[len(elements)-1]
			if major := strings.TrimPrefix(name, "v"); len(elements) > 1 && major != name && major != "" && strings.Trim(major, "0123456789") == "" {
				name = elements[len(elements)-2]
			}
			name, _, _ = strings.Cut(name, ".")
			name = strings.ReplaceAll(strings.TrimPrefix(name, "go-"), "-", "_")
		}
		if name != "_" && name != "." {
			names[name] = path
		}
	}
	return names
}

func (c *censusModule) file(path string) (*ast.File, error) {
	if file, ok := c.parsed[path]; ok {
		return file, nil
	}
	file, err := parser.ParseFile(c.fset, path, nil, 0)
	if err != nil {
		return nil, err
	}
	c.parsed[path] = file
	return file, nil
}

func (c *censusModule) mentioning(path, name string) (*ast.File, error) {
	if file, ok := c.parsed[path]; ok {
		return file, nil
	}
	src, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(src, []byte(name)) {
		return nil, err
	}
	return c.file(path)
}

func (c *censusModule) moduleDir(path string) (string, bool) {
	if path == c.path {
		return ".", true
	}
	return strings.CutPrefix(path, c.path+"/")
}

func (c *censusModule) importPath(dir string) string {
	if dir == "." {
		return c.path
	}
	return c.path + "/" + dir
}

func (c *censusModule) dirOf(path string) string {
	dir, err := filepath.Rel(c.root, filepath.Dir(path))
	if err != nil {
		return filepath.ToSlash(filepath.Dir(path))
	}
	return filepath.ToSlash(dir)
}

func (c *censusModule) at(n ast.Node) string {
	position := c.fset.Position(n.Pos())
	name := position.Filename
	if rel, err := filepath.Rel(c.root, name); err == nil {
		name = filepath.ToSlash(rel)
	}
	return name + ":" + strconv.Itoa(position.Line)
}

func (c *censusModule) text(x ast.Expr) string {
	var text strings.Builder
	if err := printer.Fprint(&text, c.fset, x); err != nil {
		return "?"
	}
	return text.String()
}
