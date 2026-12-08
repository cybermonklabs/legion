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
	"strconv"
	"strings"
	"testing"
)

// censusGiveUps are the calls a caller can give up on, each of which leaves its function running
// when its context, its first argument, ends: by the directory of the package that declares them,
// under the module's root, and their names. A call names one by its bare name inside that package
// and by the package's import name elsewhere (bus.BoundedOn), an instance of its type parameter
// (BoundedOn[uint64]) included; cistore's kvCall is unexported, so only cistore names it.
var censusGiveUps = map[string]map[string]bool{
	"internal/bus":     {"Bounded": true, "BoundedOn": true, "BoundedOnConnection": true},
	"internal/cistore": {"kvCall": true},
}

// censusLegacyWrites are the bucket writes of a handle given no context: bus.KeyValue's legacy
// writes, which take none and wait out their own JetStream MaxWait whatever their caller does.
var censusLegacyWrites = map[string]bool{
	"Put": true, "PutString": true, "Create": true, "Update": true, "Delete": true, "Purge": true,
}

// censusContextWrites are the writes of bus.KeyValue that take a context as their first argument
// and send under it.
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
// node_modules left out). Every function or method with a context.Context parameter is checked
// for legacy bus.KeyValue writes, including writes through its fields and returned handles.
// No such direct write is allowlisted. It also finds each function literal passed to a give-up
// call (censusGiveUps), whose first argument is its caller's context. Inside the literal:
//
//   - a call of Put, PutString, Create, Update, Delete or Purge is a write through a handle given
//     no context. One whose first argument is the caller's context is a jetstream handle's, which
//     takes its context first, and is bound: kvchunk's PurgeMarkers purges a stream subject so.
//   - a call of CreateWithin, UpdateWithin, PutWithin, DeleteWithin, DeleteAt or DeleteAtRead,
//     the writes of bus.KeyValue that take a context first, is bound when that context is the
//     caller's (the same identifier or selector text), and is given another context than its
//     caller's otherwise. DeleteAt and DeleteAtRead count by that argument because each of their
//     deletes goes through DeleteWithin under it
//     (TestEveryDeleteOfDeleteAtAndDeleteAtReadGoesUnderItsCallersContext).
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
// It logs each bound write and each call it cannot follow, then reports each write given no
// context, or another context than its caller's, by file and line, and only then its two guards:
// it fails when it read no such literal or no bound write, since a census that enumerated nothing
// has passed nothing.
//
// Not proven:
//
//   - a name reassigned after the give-up call: a write is judged by the text of its context
//     argument (in a callee or a function read for a parameter or a field, by the parameter it
//     names), so a literal or a callee that assigns that name again before the write is read as
//     bound; and a function value is read where it is declared or a literal sets it, so a local
//     assigned another function later, or a field set after its literal, is not read;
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
	for _, site := range census.unfollowed {
		t.Log(site)
	}
	t.Logf("%d Go files, %d context-bearing functions, %d function literals passed to a give-up call, %d bucket writes given their caller's context, %d given none or another, %d calls not followed",
		census.files, census.contextFunctions, census.literals, len(census.bound), len(census.unbound), len(census.unfollowed))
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
	t.Run("a reverted PutProject is rejected", func(t *testing.T) {
		path := filepath.Join(root, "internal", "legionagents", "project.go")
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		file, err := parser.ParseFile(census.fset, path, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		reverted := false
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "PutWithin" {
				sel.Sel.Name = "Put"
				call.Args = call.Args[1:]
				reverted = true
			}
			return true
		})
		probe := *census
		probe.unbound = nil
		probe.readContextWrites(path, file)
		if !reverted || len(probe.unbound) != 1 || !strings.Contains(probe.unbound[0], "internal/legionagents/project.go:") {
			t.Fatalf("the census did not reject PutProject reverted to legacy Put: reverted %t, findings %v", reverted, probe.unbound)
		}
		t.Log(probe.unbound[0])
	})
}

// censusModule is what the census read of the module under root.
type censusModule struct {
	root      string // the module's directory
	path      string // its module path, from its go.mod
	fset      *token.FileSet
	packages  map[string]*censusPackage // by directory under root, slash-separated
	importers map[string][]string       // the non-test files that import each package of the module, by its import path
	parsed    map[string]*ast.File      // files read again with their names resolved, by path

	files, literals, contextFunctions int
	bound, unbound, unfollowed        []string
}

// censusPackage is one directory's declarations: its non-test files, the files that declare each
// function and each method by its name, the names of its types, and the fields of function type
// of each of its struct types, by the type's name.
type censusPackage struct {
	name           string
	files          []string
	funcs, methods map[string][]string
	types          map[string]bool
	fields         map[string]map[string]bool
}

// censusScope is where a call the census reads stands: the function declaration it is in (nil at
// a package's top level), its package's directory under the module's root, and its file's import
// names, to their paths.
type censusScope struct {
	fn      *ast.FuncDecl
	dir     string
	imports map[string]string
}

// censusSite is a give-up call whose literal the census reads.
type censusSite struct {
	censusScope        // where the call stands
	giveUp      string // the call as written: BoundedOn, bus.BoundedOn
	context     string // its first argument as written
}

// censusValue is a call of a function value, a parameter or a function field, inside site's
// literal or inside a callee of it, and what the census has read for it.
type censusValue struct {
	site    censusSite
	via     string // the callee the call is in, as judge names it; "" in the literal
	call    *ast.CallExpr
	callers func(ast.Expr) bool  // whether an argument of call is its caller's context
	read    map[ast.Node]bool    // the bodies of the functions read for it, each read once
	passed  map[censusParam]bool // the parameters followed to their function's calls, each once
}

// censusParam is a parameter of a function declaration: the declaration's position, and the
// parameter's among its parameters.
type censusParam struct {
	fn token.Pos
	at int
}

// readCensus indexes every non-test Go file under root, then reads give-up closures and direct
// context-bearing entry points. Parsed files are shared by both passes.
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

// index adds file's declarations to its directory's, and file to the importers of each package of
// the module it imports.
func (c *censusModule) index(path string, file *ast.File) {
	dir := c.dirOf(path)
	p := c.packages[dir]
	if p == nil {
		p = &censusPackage{name: file.Name.Name, funcs: map[string][]string{}, methods: map[string][]string{}, types: map[string]bool{}, fields: map[string]map[string]bool{}}
		c.packages[dir] = p
	}
	if p.name == "main" {
		// A program kept beside a package behind a build tag does not name the package.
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

// censusMayGiveUp reports whether file calls anything named as a give-up call is.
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

// readSites reads each give-up call of the file at path.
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
		site := censusSite{censusScope: censusScope{fn: fn, dir: dir, imports: imports}, giveUp: giveUp, context: c.text(call.Args[0])}
		given := call.Args[len(call.Args)-1]
		lit, ok := given.(*ast.FuncLit)
		if !ok {
			c.unfollow(site, "", call, given, "its function is no literal")
			return true
		}
		c.literals++
		c.readLiteral(site, lit)
		return true
	})
	return nil
}

// readContextWrites rejects legacy writes on a bus.KeyValue in every context-bearing function.
// Receiver types are resolved from parameters, locals, struct fields and declared call results,
// so unrelated Put/Delete methods (caches, sync.Map and other stores) are not bucket writes.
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

// namedType resolves a named type in its declaring file; pointer and generic wrappers do not
// change the package and name. Anonymous types have no name.
func (c *censusModule) namedType(in censusScope, typ ast.Expr) (string, string) {
	if star, ok := typ.(*ast.StarExpr); ok {
		return c.namedType(in, star.X)
	}
	switch typ := censusCallee(typ).(type) {
	case *ast.Ident:
		return c.importPath(in.dir), typ.Name
	case *ast.SelectorExpr:
		if pkg, ok := censusPackagePath(typ.X, in.imports); ok {
			return pkg, typ.Sel.Name
		}
	}
	return "", ""
}

// expressionType follows the declarations that give x its type, without building the module.
// Each expression is followed once, so recursive declarations cannot loop.
func (c *censusModule) expressionType(in censusScope, x ast.Expr, seen map[ast.Node]bool) (string, string) {
	if x == nil || seen[x] {
		return "", ""
	}
	seen[x] = true
	switch x := censusCallee(x).(type) {
	case *ast.Ident:
		typ, value := censusDeclared(x)
		if typ != nil {
			return c.namedType(in, typ)
		}
		if value != nil {
			return c.expressionType(in, value, seen)
		}
		if x.Obj != nil {
			if decl, ok := x.Obj.Decl.(*ast.AssignStmt); ok && len(decl.Rhs) == 1 {
				if call, ok := decl.Rhs[0].(*ast.CallExpr); ok {
					for at, lhs := range decl.Lhs {
						if lhs == x || c.text(lhs) == x.Name {
							return c.resultType(in, call, at, seen)
						}
					}
				}
			}
		}
	case *ast.UnaryExpr:
		return c.expressionType(in, x.X, seen)
	case *ast.StarExpr:
		return c.expressionType(in, x.X, seen)
	case *ast.CompositeLit:
		return c.namedType(in, x.Type)
	case *ast.CallExpr:
		return c.resultType(in, x, 0, seen)
	case *ast.SelectorExpr:
		pkg, name := c.expressionType(in, x.X, seen)
		dir, local := c.moduleDir(pkg)
		if !local || c.packages[dir] == nil {
			break
		}
		for _, path := range c.packages[dir].files {
			file, err := c.file(path)
			if err != nil {
				continue
			}
			for _, decl := range file.Decls {
				gen, ok := decl.(*ast.GenDecl)
				if !ok {
					continue
				}
				for _, spec := range gen.Specs {
					spec, ok := spec.(*ast.TypeSpec)
					if !ok || spec.Name.Name != name {
						continue
					}
					st, ok := spec.Type.(*ast.StructType)
					if !ok {
						continue
					}
					scope := censusScope{dir: dir, imports: c.importsOf(file)}
					for _, field := range st.Fields.List {
						for _, fieldName := range field.Names {
							if fieldName.Name == x.Sel.Name {
								return c.namedType(scope, field.Type)
							}
						}
						if _, embedded := c.namedType(scope, field.Type); len(field.Names) == 0 && embedded == x.Sel.Name {
							return c.namedType(scope, field.Type)
						}
					}
				}
			}
		}
	}
	return "", ""
}

// resultType is the named type of result at of call, resolved through its function declaration.
func (c *censusModule) resultType(in censusScope, call *ast.CallExpr, at int, seen map[ast.Node]bool) (string, string) {
	dir, name, receiver := in.dir, "", ""
	switch fun := censusCallee(call.Fun).(type) {
	case *ast.Ident:
		name = fun.Name
	case *ast.SelectorExpr:
		name = fun.Sel.Name
		pkg, imported := censusPackagePath(fun.X, in.imports)
		if !imported {
			pkg, receiver = c.expressionType(in, fun.X, seen)
		}
		var local bool
		if dir, local = c.moduleDir(pkg); !local {
			return "", ""
		}
	default:
		return "", ""
	}
	p := c.packages[dir]
	if p == nil {
		return "", ""
	}
	files := p.funcs[name]
	if receiver != "" {
		files = p.methods[name]
	}
	for _, path := range files {
		file, err := c.file(path)
		if err != nil {
			continue
		}
		scope := censusScope{dir: dir, imports: c.importsOf(file)}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != name || fn.Type.Results == nil || (fn.Recv != nil) != (receiver != "") {
				continue
			}
			if fn.Recv != nil {
				if _, got := c.namedType(scope, fn.Recv.List[0].Type); got != receiver {
					continue
				}
			}
			index := 0
			for _, result := range fn.Type.Results.List {
				count := max(1, len(result.Names))
				if at >= index && at < index+count {
					return c.namedType(scope, result.Type)
				}
				index += count
			}
		}
	}
	return "", ""
}

// giveUpName is call as written when it is a give-up call (censusGiveUps), and "" otherwise.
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

// readLiteral judges each write inside lit, and follows each other call that passes an argument.
// A give-up call inside it is a site of its own, read with its own context.
func (c *censusModule) readLiteral(site censusSite, lit *ast.FuncLit) {
	callers := func(arg ast.Expr) bool { return c.text(arg) == site.context }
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

// judge names the write call, through sel, bound when callers reports its first argument to be
// its caller's context, and unbound otherwise. via names the callee a literal called that holds
// it, and is "" for a write in the literal itself.
func (c *censusModule) judge(site censusSite, via string, call *ast.CallExpr, sel *ast.SelectorExpr, callers func(ast.Expr) bool) {
	where := c.at(call) + ": " + c.text(sel.X) + "." + sel.Sel.Name + " inside " + via + site.giveUp
	switch {
	case len(call.Args) > 0 && callers(call.Args[0]):
		c.bound = append(c.bound, where+", given its caller's context")
	case censusContextWrites[sel.Sel.Name]:
		c.unbound = append(c.unbound, where+", given another context than its caller's")
	default:
		c.unbound = append(c.unbound, where+", through a handle given no context")
	}
}

// follow reads the callee of call, a call in site's literal that is no write, for the writes on
// its parameters, where the callee is declared in the module, and logs it where it cannot. A call
// of a parameter or of a function field is read as followValue reads it. callers reports an
// argument of call to be its caller's context.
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
			// A conversion, or a predeclared function: neither writes a bucket.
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
				// A conversion, which writes no bucket.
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
		// A literal is read where it stands, inside the one it is in; the rest are conversions.
	default:
		if len(call.Args) > 0 {
			c.unfollow(site, "", call, fun, "a function value")
		}
	}
}

// readCallees reads each function or method named name declared in files, the callees of call,
// for the writes on its parameters, judged against the parameters call passes site's context to,
// and for the calls of its parameters and function fields (followValue).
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
			params, contexts := censusParams(fn.Type, call, func(arg ast.Expr) bool { return c.text(arg) == site.context })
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

// followValue reads the functions call may call, where call, standing in scope in, calls a
// parameter of in's function (head(ctx, value) in kvchunk.Write) or a function field of a struct
// type of the module (w.send(ctx, at), w a roleClaimWrite), and reports false for any other call.
// via names the callee call is in, and is "" in site's literal; callers reports an argument of
// call to be its caller's context.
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

// passedTo reads, as the function v calls, the argument each call of fn, declared in package dir,
// in the module's non-test files hands its parameter at (callsOf). Each parameter is followed
// once for v.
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

// setIn reads, as the function v calls, the value of field that each composite literal of the
// struct type name, declared in package dir, sets by its key: in dir's non-test files and, where
// name is exported, in those of each package that imports dir's.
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

// given reads value, handed at at (a call, or a literal's key) standing in scope in, as the
// function v calls: a function literal, a local declared with one, a function of the module it
// names, or a parameter of in's function, read at that function's calls (passedTo).
// It logs any other value as one it cannot follow.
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
			// A nil function writes nothing.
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

// givenFunc reads each function named name declared in package dir, handed at at, as the
// function v calls.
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

// readValue judges each write in body, the body of a function of type typ that v calls, handed at
// at, in package dir: a write that takes a context is bound when that context is typ's parameter
// at a position v's call passes its caller's context to. A give-up call in it is a site of its
// own, and no other call in it is followed.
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

// callsOf calls each with each call of fn, declared in package dir, in the module's non-test
// files, and the scope it stands in: a function by its name in dir and by pkg.Name in a package
// that imports dir's, and a method by its name, called on anything but a package, in dir alone,
// as follow resolves a callee.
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

// eachFile calls each with each non-test file of package dir, and where wide of each package that
// imports dir's, whose text holds name, parsed with its names resolved.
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

// structOf is the package directory and the name of the struct type x, a parameter or a local, is
// declared with (T or *T, the type it is given or of the composite literal := declares it with),
// where that type is declared in the module and has a field of function type.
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

// namesType reports whether t, a composite literal's type standing in scope in, names the type
// name declared in package dir: by its name in dir, by pkg.Name elsewhere.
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

// unfollow logs call, inside site's literal or inside the callee via names ("" in the literal), as
// one the census cannot follow, and why.
func (c *censusModule) unfollow(site censusSite, via string, call *ast.CallExpr, fun ast.Expr, why string) {
	c.unfollowed = append(c.unfollowed, c.at(call)+": cannot follow "+c.text(fun)+" inside "+via+site.giveUp+": "+why)
}

// unfollowValue logs v's call as one the census cannot follow, and why.
func (c *censusModule) unfollowValue(v *censusValue, why string) {
	c.unfollow(v.site, v.via, v.call, censusCallee(v.call.Fun), why)
}

// censusParams are the parameters of a function of type typ, and those of them call passes its
// caller's context to, which callers reports of an argument.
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

// censusWrite is call's selector when call is a write of a handle (censusLegacyWrites,
// censusContextWrites): a method call by one of those names, not a function of an imported package.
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

// censusPackagePath is the import path x names, when x is the name of one of its file's imports.
func censusPackagePath(x ast.Expr, imports map[string]string) (string, bool) {
	ident, ok := x.(*ast.Ident)
	if !ok || ident.Obj != nil {
		return "", false
	}
	path, ok := imports[ident.Name]
	return path, ok
}

// censusCallee is fun without its parentheses and type arguments.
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

// censusRoot is the name x is read through: kv in kv, s in s.kv and r in r.roles().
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

// censusInspect calls each, as ast.Inspect calls its function, with each node of file's
// declarations and the function declaration it is in, nil at the package's top level.
func censusInspect(file *ast.File, each func(n ast.Node, fn *ast.FuncDecl) bool) {
	for _, decl := range file.Decls {
		fn, _ := decl.(*ast.FuncDecl)
		ast.Inspect(decl, func(n ast.Node) bool { return each(n, fn) })
	}
}

// censusParamAt is the position among fn's parameters of the one x names, where x names one of
// them and it is not variadic.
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

// censusDeclared is the type and the value x is declared with, where x names a parameter or a
// local: a parameter's type, a var's type and value, or the value := declares it with. Either is
// nil where the declaration gives none.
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

// censusLiteralType is the type of the composite literal value is, or points to.
func censusLiteralType(value ast.Expr) ast.Expr {
	if ref, ok := value.(*ast.UnaryExpr); ok && ref.Op == token.AND {
		value = ref.X
	}
	if lit, ok := value.(*ast.CompositeLit); ok {
		return lit.Type
	}
	return nil
}

// importsOf is file's import names, to their paths: the name an import gives, a package of the
// module's own name, or the name its path ends in (nats for github.com/nats-io/nats.go, pgx for
// github.com/jackc/pgx/v5).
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

// file is the file at path parsed with its names resolved, parsed once.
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

// mentioning is the file at path as file reads it, where its text holds name, and nil otherwise.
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

// moduleDir is the directory under the module's root of the package at the import path path,
// when it is one of the module's.
func (c *censusModule) moduleDir(path string) (string, bool) {
	if path == c.path {
		return ".", true
	}
	return strings.CutPrefix(path, c.path+"/")
}

// importPath is the import path of the module's package in the directory dir under its root.
func (c *censusModule) importPath(dir string) string {
	if dir == "." {
		return c.path
	}
	return c.path + "/" + dir
}

// dirOf is the directory under the module's root of the file at path, slash-separated.
func (c *censusModule) dirOf(path string) string {
	dir, err := filepath.Rel(c.root, filepath.Dir(path))
	if err != nil {
		return filepath.ToSlash(filepath.Dir(path))
	}
	return filepath.ToSlash(dir)
}

// at is the file, under the module's root, and the line of n.
func (c *censusModule) at(n ast.Node) string {
	position := c.fset.Position(n.Pos())
	name := position.Filename
	if rel, err := filepath.Rel(c.root, name); err == nil {
		name = filepath.ToSlash(rel)
	}
	return name + ":" + strconv.Itoa(position.Line)
}

// text is x as source.
func (c *censusModule) text(x ast.Expr) string {
	var text strings.Builder
	if err := printer.Fprint(&text, c.fset, x); err != nil {
		return "?"
	}
	return text.String()
}
