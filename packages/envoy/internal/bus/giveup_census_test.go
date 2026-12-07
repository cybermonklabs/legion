package bus

import (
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
// that gave the request's proof back (Tester4926's finding on #4926).
//
// The census reads every non-test Go file under the module's root (testdata, vendor and
// node_modules left out) and finds each function literal passed to one of those calls
// (censusGiveUps), whose first argument is its caller's context. Inside the literal:
//
//   - a call of Put, PutString, Create, Update, Delete or Purge is a write through a handle given
//     no context. One whose first argument is the caller's context is a jetstream handle's, which
//     takes its context first, and is bound: kvchunk's PurgeMarkers purges a stream subject so.
//   - a call of CreateWithin, UpdateWithin, PutWithin, DeleteWithin, DeleteAt or DeleteAtRead,
//     the writes of bus.KeyValue that take a context first, is bound when that context is the
//     caller's (the same identifier or selector text), and is given another context than its
//     caller's otherwise. DeleteAt and DeleteAtRead count by that argument because each of their
//     deletes goes through DeleteWithin under it
//     (TestEveryDeleteOfDeleteAtAndDeleteAtReadGoesUnderItsCallersContext, control C-4926-10).
//   - any other call that passes an argument is followed one call deep, to a function or method
//     declared in a non-test file of the module: by its name in the literal's own package, by
//     pkg.Name in another package of the module (kvchunk.Write), and a method call
//     (r.readForStop(ctx, kv, …)) to each method of that name declared in the literal's package.
//     The census reads the callee's writes on its parameters as above, and a write there that
//     takes a context is bound when that context is the parameter the call passed the caller's
//     context to. A callee it cannot resolve (an interface method, a function value such as
//     kvchunk.Write's head or a roleClaimWrite's send, a function of another module) is logged by
//     file and line ("cannot follow"), and so is a give-up call whose function is no literal;
//     neither is ever counted as bound.
//
// It logs each bound write and each call it cannot follow, then reports each write given no
// context, or another context than its caller's, by file and line, and only then its two guards:
// it fails when it read no such literal or no bound write, since a census that enumerated nothing
// has passed nothing.
//
// Not proven:
//
//   - a name reassigned after the give-up call: a write is judged by the text of its context
//     argument (in a callee, by the parameter it names), so a literal or a callee that assigns
//     that name again before the write is read as bound;
//   - a handle passed deeper than one call: a callee's own calls are not followed, and nor are the
//     writes a callee makes through anything but its parameters (its receiver, a handle it reads
//     from a field). A method call is followed by its name alone, whatever its receiver's type.
//   - a write behind a function value: kvchunk.Write's head, which session's known.go and
//     known_principal.go and store's interest_chunks.go hand it, and a roleClaimWrite's send in
//     store's roles.go, a struct field. The census logs each such call ("cannot follow") and reads
//     no write behind it, so those writes pass their caller's context by the code alone, and the
//     log names each call a reader must check.
//
// Control (C-4926-12): the base's give-up sites (821db41e), each legacy write of which goes
// through a handle given no context. With this file laid over the base, the census fails there
// naming each by file and line, `through a handle given no context`: `s.kv.Create(key, nil)` in
// cmd/listener's CheckAndSetDPoPProofUsed (Tester4926's qJ), or `kv.Put(key, buf)` in cistore's
// requestVerify.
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
	t.Logf("%d Go files, %d function literals passed to a give-up call, %d bucket writes in them or one call deep given their caller's context, %d given none or another, %d calls not followed",
		census.files, census.literals, len(census.bound), len(census.unbound), len(census.unfollowed))
	for _, site := range census.unbound {
		t.Error(site)
	}
	if census.literals == 0 {
		t.Errorf("UNKNOWN: the census read no function literal passed to a give-up call under %s; it enumerated nothing, so it shows nothing", root)
	}
	if len(census.bound) == 0 {
		t.Errorf("UNKNOWN: the census read no bucket write given its caller's context under %s; it recognised none, so it shows nothing", root)
	}
}

// censusModule is what the census read of the module under root.
type censusModule struct {
	root     string // the module's directory
	path     string // its module path, from its go.mod
	fset     *token.FileSet
	packages map[string]*censusPackage // by directory under root, slash-separated
	parsed   map[string]*ast.File      // files read again with their names resolved, by path

	files, literals            int
	bound, unbound, unfollowed []string
}

// censusPackage is one directory's declarations: the files that declare each function and each
// method by its name, and the names of its types.
type censusPackage struct {
	name           string
	funcs, methods map[string][]string
	types          map[string]bool
}

// censusSite is a give-up call whose literal the census reads.
type censusSite struct {
	dir     string            // its package's directory under the module's root
	imports map[string]string // its file's import names, to their paths
	giveUp  string            // the call as written: BoundedOn, bus.BoundedOn
	context string            // its first argument as written
}

// readCensus reads every non-test Go file under root once for its declarations, and then each
// file that may hold a give-up call again, with its names resolved, for the writes in it.
func readCensus(root string) (*censusModule, error) {
	c := &censusModule{root: root, fset: token.NewFileSet(), packages: map[string]*censusPackage{}, parsed: map[string]*ast.File{}}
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
	return c, nil
}

// index adds file's declarations to its directory's.
func (c *censusModule) index(path string, file *ast.File) {
	dir := c.dirOf(path)
	p := c.packages[dir]
	if p == nil {
		p = &censusPackage{name: file.Name.Name, funcs: map[string][]string{}, methods: map[string][]string{}, types: map[string]bool{}}
		c.packages[dir] = p
	}
	if p.name == "main" {
		// A program kept beside a package behind a build tag does not name the package.
		p.name = file.Name.Name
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
				if spec, ok := spec.(*ast.TypeSpec); ok {
					p.types[spec.Name.Name] = true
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
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		giveUp := c.giveUpName(dir, imports, call)
		if giveUp == "" || len(call.Args) < 2 {
			return true
		}
		site := censusSite{dir: dir, imports: imports, giveUp: giveUp, context: c.text(call.Args[0])}
		fn := call.Args[len(call.Args)-1]
		lit, ok := fn.(*ast.FuncLit)
		if !ok {
			c.unfollow(site, call, fn, "its function is no literal")
			return true
		}
		c.literals++
		c.readLiteral(site, lit)
		return true
	})
	return nil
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
	ast.Inspect(lit.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if c.giveUpName(site.dir, site.imports, call) != "" {
			return false
		}
		if sel, ok := censusWrite(call, site.imports); ok {
			c.judge(site, "", call, sel, func(arg ast.Expr) bool { return c.text(arg) == site.context })
			return true
		}
		c.follow(site, call)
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
// its parameters, where the callee is declared in the module, and logs it where it cannot.
func (c *censusModule) follow(site censusSite, call *ast.CallExpr) {
	fun := censusCallee(call.Fun)
	switch f := fun.(type) {
	case *ast.Ident:
		if f.Obj != nil && f.Obj.Kind == ast.Var {
			c.unfollow(site, call, fun, "a function value")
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
			c.unfollow(site, call, fun, "no function "+f.Name+" is declared in package "+site.dir+": a function value")
		}
	case *ast.SelectorExpr:
		if len(call.Args) == 0 {
			return
		}
		if path, ok := censusPackagePath(f.X, site.imports); ok {
			dir, in := c.moduleDir(path)
			p := c.packages[dir]
			switch {
			case !in:
				c.unfollow(site, call, fun, "a function of another module, "+path)
			case p == nil:
				c.unfollow(site, call, fun, "package "+path+" holds no non-test file the census read")
			case len(p.funcs[f.Sel.Name]) > 0:
				c.readCallees(site, call, p.funcs[f.Sel.Name], f.Sel.Name, false)
			case p.types[f.Sel.Name]:
				// A conversion, which writes no bucket.
			default:
				c.unfollow(site, call, fun, "no function "+f.Sel.Name+" is declared in package "+dir+": a function value")
			}
			return
		}
		if files := c.packages[site.dir].methods[f.Sel.Name]; len(files) > 0 {
			c.readCallees(site, call, files, f.Sel.Name, true)
			return
		}
		c.unfollow(site, call, fun, "no method "+f.Sel.Name+" is declared in package "+site.dir+": an interface method, a function value or another package's method")
	case *ast.FuncLit, *ast.ArrayType, *ast.MapType, *ast.ChanType, *ast.FuncType, *ast.InterfaceType, *ast.StructType, *ast.StarExpr:
		// A literal is read where it stands, inside the one it is in; the rest are conversions.
	default:
		if len(call.Args) > 0 {
			c.unfollow(site, call, fun, "a function value")
		}
	}
}

// readCallees reads each function or method named name declared in files, the callees of call,
// for the writes on its parameters, judged against the parameters call passes site's context to.
func (c *censusModule) readCallees(site censusSite, call *ast.CallExpr, files []string, name string, method bool) {
	via := c.text(censusCallee(call.Fun)) + " (called at " + c.at(call) + ") inside "
	for _, path := range files {
		file, err := c.file(path)
		if err != nil {
			c.unfollow(site, call, call.Fun, "read "+path+": "+err.Error())
			continue
		}
		imports := c.importsOf(file)
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != name || (fn.Recv != nil) != method {
				continue
			}
			if fn.Body == nil {
				c.unfollow(site, call, call.Fun, "it is declared with no body, at "+c.at(fn))
				continue
			}
			params, contexts := censusParams(fn, call, func(arg ast.Expr) bool { return c.text(arg) == site.context })
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				write, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := censusWrite(write, imports)
				if !ok {
					return true
				}
				if root := censusRoot(sel.X); root == nil || root.Obj == nil || !params[root.Obj] {
					return true
				}
				c.judge(site, via, write, sel, func(arg ast.Expr) bool {
					ident, ok := arg.(*ast.Ident)
					return ok && ident.Obj != nil && contexts[ident.Obj]
				})
				return true
			})
		}
	}
}

// unfollow logs call, inside site's literal, as one the census cannot follow, and why.
func (c *censusModule) unfollow(site censusSite, call *ast.CallExpr, fun ast.Expr, why string) {
	c.unfollowed = append(c.unfollowed, c.at(call)+": cannot follow "+c.text(fun)+" inside "+site.giveUp+": "+why)
}

// censusParams are fn's parameters, and those of them call passes its caller's context to, which
// callers reports of an argument.
func censusParams(fn *ast.FuncDecl, call *ast.CallExpr, callers func(ast.Expr) bool) (params, contexts map[*ast.Object]bool) {
	var names []*ast.Ident
	variadic := false
	for _, field := range fn.Type.Params.List {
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

// moduleDir is the directory under the module's root of the package at the import path path,
// when it is one of the module's.
func (c *censusModule) moduleDir(path string) (string, bool) {
	if path == c.path {
		return ".", true
	}
	return strings.CutPrefix(path, c.path+"/")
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
