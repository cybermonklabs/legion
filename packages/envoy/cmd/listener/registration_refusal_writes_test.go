package main

import (
	"fmt"
	"go/ast"
	"go/build"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Every answer of the registration route (POST /v1/interests/subscribe) that is no 2xx answer
// is written through the registration refusal writer, a method of registrationRefusals, which
// counts it under its cause, or after the route's count of its cause (registrationRefusals.count)
// in the same block. The route is read from the listener's sources: the handler of each Handle
// and HandleFunc whose pattern serves the route's path, the /v1/ middleware among them, and each
// function of the package they name, transitively, outside the branches the route's path cannot
// take. Those sources are all Bazel gives the test, so a name of another package stays
// unresolved. A function value handed the writer is followed through each definition of a local
// value and each result of a function it calls to the functions of the package it can hold, and
// each of them is handed the writer. An answer written there any other way - a method of the
// http.ResponseWriter other than Header, called or taken as a method value, or the writer handed to
// a function of another package or to a function value the check cannot follow - fails, naming the
// functions that reach it; a call that hands the writer a 2xx status of net/http writes no refusal.
// Controls, each added at the start of the route's handler: a bare writeJSONError fails, and the
// same refusal through registrationRefusals.writeError beside it does not; http.Error handed the
// writer through a local function value fails; and WriteHeader called through a method value of
// the writer fails.
func TestEveryRegistrationRefusalIsWrittenThroughTheRefusalWriter(t *testing.T) {
	t.Parallel()
	texts := readListenerTexts(t, ".")
	code := checkListenerCode(t, texts)
	route := code.registrationRoute(t)
	for _, write := range route.writes {
		t.Errorf("%s: %s writes an answer of %s around the registration refusal writer, reached by %s; write the refusal through a method of registrationRefusals, which counts it under its cause",
			code.position(write.at), write.write, subscribeRoute, route.chain(write))
	}
	for _, control := range []struct {
		name, write, text string
		caught, remedy    int
	}{
		{name: "control", write: "bare writeJSONError", caught: 1, remedy: 2,
			text: "\nwriteJSONError(%[1]s, http.StatusTeapot, \"control\")\n(*registrationRefusals)(nil).writeError(%[1]s, %[2]s, registrationRefusal(\"control\"), http.StatusTeapot, \"control\")\n"},
		{name: "function_value_control", write: "http.Error handed the writer through a local function value", caught: 2,
			text: "\ncontrolRefusal := http.Error\ncontrolRefusal(%[1]s, \"control\", http.StatusTeapot)\n"},
		{name: "method_value_control", write: "WriteHeader called through a method value of the writer", caught: 1,
			text: "\ncontrolWrite := %[1]s.WriteHeader\ncontrolWrite(http.StatusTeapot)\n"},
	} {
		t.Run(control.name, func(t *testing.T) {
			t.Parallel()
			file, offset, opening, writer, request := route.handlerOpening(t)
			caught, remedy := opening+control.caught, opening+control.remedy
			inserted := maps.Clone(texts)
			inserted[file] = slices.Concat(texts[file][:offset], fmt.Appendf(nil, control.text, writer, request), texts[file][offset:])
			controlCode := checkListenerCode(t, inserted)
			checked := controlCode.registrationRoute(t)
			failed := false
			for _, write := range checked.writes {
				lines := checked.lines(write, file)
				failed = failed || lines[caught]
				if control.remedy > 0 && lines[remedy] {
					t.Errorf("the refusal written through registrationRefusals.writeError at %s:%d was read as one written around it: %s writes at %s, reached by %s",
						file, remedy, write.write, controlCode.position(write.at), checked.chain(write))
				}
			}
			if !failed {
				t.Errorf("the %s added at %s:%d, at the start of the route's handler, failed nothing", control.write, file, caught)
			}
		})
	}
}

type listenerCode struct {
	fset  *token.FileSet
	files map[string]*ast.File
	pkg   *types.Package
	info  *types.Info
	decls map[*types.Func]*ast.FuncDecl
}

func readListenerTexts(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	texts := map[string][]byte{}
	for _, file := range paths {
		name := filepath.Base(file)
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		built, err := build.Default.MatchFile(dir, name)
		if err != nil {
			t.Fatalf("read the build constraints of %s: %v", file, err)
		}
		if !built {
			continue
		}
		if texts[name], err = os.ReadFile(file); err != nil {
			t.Fatal(err)
		}
	}
	if len(texts) == 0 {
		t.Fatalf("UNKNOWN: %s holds no Go source of the listener, so the check would read nothing", dir)
	}
	return texts
}

func checkListenerCode(t *testing.T, texts map[string][]byte) *listenerCode {
	t.Helper()
	code := &listenerCode{fset: token.NewFileSet(), files: map[string]*ast.File{}, decls: map[*types.Func]*ast.FuncDecl{}, info: &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{},
		Defs:  map[*ast.Ident]types.Object{},
		Uses:  map[*ast.Ident]types.Object{},
	}}
	var files []*ast.File
	for _, name := range slices.Sorted(maps.Keys(texts)) {
		file, err := parser.ParseFile(code.fset, name, texts[name], parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		code.files[name] = file
		files = append(files, file)
	}
	config := types.Config{Importer: unreadImports{}, Error: func(error) {}}
	code.pkg, _ = config.Check("main", code.fset, files, code.info)
	for _, file := range files {
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
				if obj, ok := code.info.Defs[fn.Name].(*types.Func); ok {
					code.decls[obj] = fn
				}
			}
		}
	}
	return code
}

type unreadImports struct{}

func (unreadImports) Import(importPath string) (*types.Package, error) {
	name := path.Base(importPath)
	if strings.TrimLeft(name, "v0123456789") == "" {
		name = path.Base(path.Dir(importPath))
	}
	name, _, _ = strings.Cut(strings.TrimPrefix(name, "go-"), ".")
	imported := types.NewPackage(importPath, strings.ReplaceAll(name, "-", "_"))
	imported.MarkComplete()
	return imported, nil
}

func (c *listenerCode) typeName(t *testing.T, name string) *types.TypeName {
	t.Helper()
	named, ok := c.pkg.Scope().Lookup(name).(*types.TypeName)
	if !ok {
		t.Fatalf("UNKNOWN: the listener's code declares no type %s", name)
	}
	return named
}

func (c *listenerCode) position(at token.Pos) string {
	p := c.fset.Position(at)
	return p.Filename + ":" + strconv.Itoa(p.Line)
}

func (c *listenerCode) netHTTP(expr ast.Expr, name string) bool {
	sel, ok := ast.Unparen(expr).(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != name {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok {
		return false
	}
	pkg, ok := c.info.Uses[id].(*types.PkgName)
	return ok && pkg.Imported().Path() == "net/http"
}

var successStatuses = map[string]int{
	"StatusOK":                   http.StatusOK,
	"StatusCreated":              http.StatusCreated,
	"StatusAccepted":             http.StatusAccepted,
	"StatusNonAuthoritativeInfo": http.StatusNonAuthoritativeInfo,
	"StatusNoContent":            http.StatusNoContent,
	"StatusResetContent":         http.StatusResetContent,
	"StatusPartialContent":       http.StatusPartialContent,
	"StatusMultiStatus":          http.StatusMultiStatus,
	"StatusAlreadyReported":      http.StatusAlreadyReported,
	"StatusIMUsed":               http.StatusIMUsed,
}

type routeHop struct {
	fn *types.Func
	at token.Pos
}

type routeWrite struct {
	at    token.Pos
	write string
	in    *types.Func
}

type routeWalk struct {
	code     *listenerCode
	refusals *types.TypeName
	writers  map[types.Object]bool
	requests map[types.Object]bool
	defs     map[types.Object][]ast.Expr
	reached  map[*types.Func]routeHop
	callers  map[*types.Func][]routeHop
	queue    []*types.Func
	handlers []*types.Func
	current  *types.Func
	counted  int
	writes   []routeWrite
}

type routeMount struct {
	path    string
	handler ast.Expr
}

func (c *listenerCode) registrationRoute(t *testing.T) *routeWalk {
	t.Helper()
	w := &routeWalk{code: c, refusals: c.typeName(t, "registrationRefusals"), writers: map[types.Object]bool{}, requests: map[types.Object]bool{},
		defs: map[types.Object][]ast.Expr{}}
	for _, file := range c.files {
		ast.Inspect(file, w.declare)
	}
	var mounts []routeMount
	muxes := map[any]int{}
	for _, name := range slices.Sorted(maps.Keys(c.files)) {
		ast.Inspect(c.files[name], func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 2 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || (sel.Sel.Name != "Handle" && sel.Sel.Name != "HandleFunc") {
				return true
			}
			pattern := c.info.Types[call.Args[0]].Value
			if pattern == nil || pattern.Kind() != constant.String {
				return true
			}
			served, serves := servedPath(constant.StringVal(pattern))
			if !serves {
				return true
			}
			var mux any = call
			if obj := w.callee(sel.X); obj != nil {
				mux = obj
			}
			mounted, known := muxes[mux]
			switch {
			case !known:
				muxes[mux] = len(mounts)
				mounts = append(mounts, routeMount{path: served, handler: call.Args[1]})
			case len(served) > len(mounts[mounted].path):
				mounts[mounted] = routeMount{path: served, handler: call.Args[1]}
			}
			return true
		})
	}
	for handed := -1; handed != len(w.writers); {
		handed = len(w.writers)
		w.reached, w.callers, w.handlers, w.counted, w.writes = map[*types.Func]routeHop{}, map[*types.Func][]routeHop{}, nil, 0, nil
		for _, mount := range mounts {
			queued := len(w.queue)
			w.handler(mount.handler, map[types.Object]bool{})
			if mount.path == subscribeRoute {
				w.handlers = append(w.handlers, w.queue[queued:]...)
			}
		}
		for len(w.queue) > 0 {
			w.current, w.queue = w.queue[0], w.queue[1:]
			w.walk(c.decls[w.current].Body)
		}
		w.current = nil
	}
	if len(w.handlers) == 0 {
		t.Fatalf("UNKNOWN: no Handle or HandleFunc of the listener's code serves %s with a handler the check can read", subscribeRoute)
	}
	if w.counted == 0 {
		t.Fatal("UNKNOWN: the route's code makes no call of the registration refusal writer, so the check read none of its refusals")
	}
	return w
}

func servedPath(pattern string) (string, bool) {
	if method, rest, found := strings.Cut(pattern, " "); found {
		if method != http.MethodPost {
			return "", false
		}
		pattern = strings.TrimLeft(rest, " ")
	}
	if _, rest, found := strings.Cut(pattern, "/"); found {
		pattern = "/" + rest
	}
	return pattern, pattern == subscribeRoute || (strings.HasSuffix(pattern, "/") && strings.HasPrefix(subscribeRoute, pattern))
}

func (w *routeWalk) declare(n ast.Node) bool {
	switch n := n.(type) {
	case *ast.Field:
		w.typed(n.Type, n.Names)
	case *ast.ValueSpec:
		if n.Type != nil {
			w.typed(n.Type, n.Names)
		}
		if len(n.Names) == len(n.Values) {
			for i, name := range n.Names {
				w.assigned(w.code.info.Defs[name], n.Values[i])
			}
		}
	case *ast.AssignStmt:
		if len(n.Lhs) != len(n.Rhs) {
			return true
		}
		for i, lhs := range n.Lhs {
			if id, ok := lhs.(*ast.Ident); ok {
				obj := w.code.info.Defs[id]
				if obj == nil {
					obj = w.code.info.Uses[id]
				}
				w.assigned(obj, n.Rhs[i])
			}
		}
	}
	return true
}

func (w *routeWalk) assigned(obj types.Object, value ast.Expr) {
	if obj == nil {
		return
	}
	w.defs[obj] = append(w.defs[obj], value)
	if w.writer(value) {
		w.writers[obj] = true
	}
}

func (w *routeWalk) typed(typ ast.Expr, names []*ast.Ident) {
	set := w.writers
	switch star, isStar := typ.(*ast.StarExpr); {
	case w.code.netHTTP(typ, "ResponseWriter"):
		if len(names) == 0 {
			names = []*ast.Ident{ast.Unparen(typ).(*ast.SelectorExpr).Sel}
		}
	case isStar && w.code.netHTTP(star.X, "Request"):
		set = w.requests
	default:
		return
	}
	for _, name := range names {
		if obj := w.code.info.Defs[name]; obj != nil {
			set[obj] = true
		}
	}
}

func (w *routeWalk) handler(expr ast.Expr, seen map[types.Object]bool) {
	if id, ok := ast.Unparen(expr).(*ast.Ident); ok {
		if local, ok := w.code.info.Uses[id].(*types.Var); ok && local.Kind() == types.LocalVar {
			if !seen[local] {
				seen[local] = true
				for _, def := range w.defs[local] {
					w.handler(def, seen)
				}
			}
			return
		}
	}
	w.walk(expr)
}

func (w *routeWalk) reach(fn *types.Func, at token.Pos) {
	fn = fn.Origin()
	if fn.Pkg() != w.code.pkg || w.refusalWriter(fn) {
		return
	}
	w.callers[fn] = append(w.callers[fn], routeHop{fn: w.current, at: at})
	if _, seen := w.reached[fn]; seen {
		return
	}
	w.reached[fn] = routeHop{fn: w.current, at: at}
	if w.code.decls[fn] != nil {
		w.queue = append(w.queue, fn)
		return
	}
	if recv := fn.Signature().Recv(); recv != nil && types.IsInterface(recv.Type()) {
		for method := range w.code.decls {
			if method.Name() == fn.Name() && method.Signature().Recv() != nil {
				w.reach(method, at)
			}
		}
	}
}

func (w *routeWalk) refusalWriter(fn *types.Func) bool {
	recv := fn.Signature().Recv()
	if recv == nil {
		return false
	}
	typ := recv.Type()
	if ptr, ok := typ.(*types.Pointer); ok {
		typ = ptr.Elem()
	}
	named, ok := typ.(*types.Named)
	return ok && named.Obj() == w.refusals
}

func (w *routeWalk) packageNamed(typ types.Type) *types.Named {
	if ptr, ok := typ.(*types.Pointer); ok {
		typ = ptr.Elem()
	}
	named, ok := typ.(*types.Named)
	if !ok || named.Obj().Pkg() != w.code.pkg {
		return nil
	}
	return named
}

func (w *routeWalk) walk(node ast.Node) {
	switch n := node.(type) {
	case *ast.BlockStmt:
		w.block(n.List)
		return
	case *ast.CaseClause:
		for _, expr := range n.List {
			w.walk(expr)
		}
		w.block(n.Body)
		return
	case *ast.CommClause:
		if n.Comm != nil {
			w.walk(n.Comm)
		}
		w.block(n.Body)
		return
	case *ast.IfStmt:
		if n.Init != nil {
			w.walk(n.Init)
		}
		if held, known := w.onRoute(n.Cond, nil, 0); !known || held {
			w.walk(n.Cond)
			w.walk(n.Body)
		}
		if n.Else != nil {
			w.walk(n.Else)
		}
		return
	case *ast.CallExpr:
		w.call(n)
		return
	case *ast.Ident:
		w.ident(n)
		return
	case *ast.SelectorExpr:
		if w.writerMethod(n) {
			w.writes = append(w.writes, routeWrite{at: n.Pos(), write: types.ExprString(n), in: w.current})
		}
	}
	ast.Inspect(node, func(child ast.Node) bool {
		if child == node {
			return true
		}
		if child != nil {
			w.walk(child)
		}
		return false
	})
}

func (w *routeWalk) block(list []ast.Stmt) {
	for _, stmt := range list {
		w.walk(stmt)
		if w.counts(stmt) {
			return
		}
	}
}

func (w *routeWalk) counts(stmt ast.Stmt) bool {
	expr, ok := stmt.(*ast.ExprStmt)
	if !ok {
		return false
	}
	call, ok := ast.Unparen(expr.X).(*ast.CallExpr)
	if !ok {
		return false
	}
	fn, ok := w.callee(call.Fun).(*types.Func)
	return ok && fn.Name() == "count" && w.refusalWriter(fn)
}

func (w *routeWalk) callee(fun ast.Expr) types.Object {
	switch fun := ast.Unparen(fun).(type) {
	case *ast.Ident:
		return w.code.info.Uses[fun]
	case *ast.SelectorExpr:
		return w.code.info.Uses[fun.Sel]
	case *ast.IndexExpr:
		return w.callee(fun.X)
	case *ast.IndexListExpr:
		return w.callee(fun.X)
	}
	return nil
}

func (w *routeWalk) ident(id *ast.Ident) {
	switch obj := w.code.info.Uses[id].(type) {
	case *types.Func:
		w.reach(obj, id.Pos())
	case *types.Var:
		named := w.packageNamed(obj.Type())
		if named == nil {
			return
		}
		for i := range named.NumMethods() {
			if method := named.Method(i); method.Name() == "ServeHTTP" {
				w.reach(method, id.Pos())
			}
		}
	}
}

func (w *routeWalk) call(call *ast.CallExpr) {
	callee := w.callee(call.Fun)
	if fn, ok := callee.(*types.Func); ok && w.refusalWriter(fn) {
		w.counted++
	}
	succeeds := slices.ContainsFunc(call.Args, w.success) && slices.ContainsFunc(call.Args, w.writer)
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		if !succeeds {
			w.walk(fun)
		}
	case *ast.SelectorExpr:
		w.walk(fun.X)
		if !succeeds {
			w.walk(fun.Sel)
		}
	default:
		w.walk(fun)
	}
	for _, arg := range call.Args {
		w.walk(arg)
	}
	if !succeeds {
		w.primitive(call, callee)
	}
}

func (w *routeWalk) success(arg ast.Expr) bool {
	sel, ok := ast.Unparen(arg).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	status, named := successStatuses[sel.Sel.Name]
	return named && w.code.netHTTP(sel, sel.Sel.Name) && status >= 200 && status < 300
}

func (w *routeWalk) primitive(call *ast.CallExpr, callee types.Object) {
	fun := ast.Unparen(call.Fun)
	sel, isSelector := fun.(*ast.SelectorExpr)
	if isSelector && w.writer(sel.X) {
		if fn, ok := callee.(*types.Func); ok && fn.Pkg() == w.code.pkg {
			return
		}
		if sel.Sel.Name != "Header" {
			w.writes = append(w.writes, routeWrite{at: call.Pos(), write: types.ExprString(fun), in: w.current})
		}
		return
	}
	if !slices.ContainsFunc(call.Args, w.writer) {
		return
	}
	if held, followed := w.funcs(fun, map[ast.Expr]bool{}); followed {
		for _, fn := range held {
			w.hand(fn.typ, call.Args)
		}
		return
	}
	if isSelector && (sel.Sel.Name == "ServeHTTP" || w.code.netHTTP(sel, "MaxBytesReader")) {
		return
	}
	w.writes = append(w.writes, routeWrite{at: call.Pos(), write: types.ExprString(fun), in: w.current})
}

func (w *routeWalk) writerMethod(sel *ast.SelectorExpr) bool {
	if sel.Sel.Name == "Header" || !w.writer(sel.X) {
		return false
	}
	switch obj := w.code.info.Uses[sel.Sel].(type) {
	case *types.Var:
		return false
	case *types.Func:
		return obj.Pkg() != w.code.pkg
	}
	return true
}

type funcValue struct {
	typ  *ast.FuncType
	body *ast.BlockStmt
}

func (w *routeWalk) funcs(fun ast.Expr, seen map[ast.Expr]bool) ([]funcValue, bool) {
	fun = ast.Unparen(fun)
	if seen[fun] {
		return nil, true
	}
	seen[fun] = true
	switch e := fun.(type) {
	case *ast.FuncLit:
		return []funcValue{{typ: e.Type, body: e.Body}}, true
	case *ast.CallExpr:
		called, followed := w.funcs(e.Fun, seen)
		var held []funcValue
		for _, fn := range called {
			ast.Inspect(fn.body, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.FuncLit:
					return false
				case *ast.ReturnStmt:
					if len(n.Results) != 1 {
						followed = false
						return false
					}
					returned, ok := w.funcs(n.Results[0], seen)
					held, followed = append(held, returned...), followed && ok
				}
				return true
			})
		}
		return held, followed
	}
	switch obj := w.callee(fun).(type) {
	case *types.Func:
		if obj.Pkg() != w.code.pkg {
			return nil, false
		}
		if decl := w.code.decls[obj.Origin()]; decl != nil {
			return []funcValue{{typ: decl.Type, body: decl.Body}}, true
		}
		return nil, true
	case *types.Var:
		if obj.Kind() != types.LocalVar || len(w.defs[obj]) == 0 {
			return nil, false
		}
		var held []funcValue
		followed := true
		for _, def := range w.defs[obj] {
			defined, ok := w.funcs(def, seen)
			held, followed = append(held, defined...), followed && ok
		}
		return held, followed
	case *types.Nil:
		return nil, true
	}
	return nil, false
}

func (w *routeWalk) hand(typ *ast.FuncType, args []ast.Expr) {
	var params []*ast.Ident
	for _, field := range typ.Params.List {
		if len(field.Names) == 0 {
			params = append(params, nil)
		}
		params = append(params, field.Names...)
	}
	for i, arg := range args {
		if i < len(params) && params[i] != nil && w.writer(arg) {
			if param := w.code.info.Defs[params[i]]; param != nil {
				w.writers[param] = true
			}
		}
	}
}

func (w *routeWalk) writer(expr ast.Expr) bool {
	var obj types.Object
	switch e := ast.Unparen(expr).(type) {
	case *ast.Ident:
		obj = w.code.info.Uses[e]
	case *ast.SelectorExpr:
		obj = w.code.info.Uses[e.Sel]
	case *ast.TypeAssertExpr:
		return w.writer(e.X)
	}
	if w.writers[obj] {
		return true
	}
	named := w.packageNamed(w.code.info.TypeOf(expr))
	if named == nil {
		return false
	}
	fields, ok := named.Underlying().(*types.Struct)
	if !ok {
		return false
	}
	for i := range fields.NumFields() {
		if field := fields.Field(i); field.Embedded() && w.writers[field] {
			return true
		}
	}
	return false
}

type routeValue struct {
	path    bool
	request bool
}

func (w *routeWalk) onRoute(cond ast.Expr, bound map[types.Object]routeValue, depth int) (held, known bool) {
	switch e := ast.Unparen(cond).(type) {
	case *ast.UnaryExpr:
		if e.Op == token.NOT {
			held, known = w.onRoute(e.X, bound, depth)
			return !held, known
		}
	case *ast.BinaryExpr:
		switch e.Op {
		case token.LAND, token.LOR:
			x, xKnown := w.onRoute(e.X, bound, depth)
			y, yKnown := w.onRoute(e.Y, bound, depth)
			decides := e.Op == token.LOR
			if (xKnown && x == decides) || (yKnown && y == decides) {
				return decides, true
			}
			return x, xKnown && yKnown
		case token.EQL, token.NEQ:
			literal, isLiteral := w.constantString(e.Y)
			other := e.X
			if !isLiteral {
				literal, isLiteral = w.constantString(e.X)
				other = e.Y
			}
			if isLiteral && w.value(other, bound).path {
				return (literal == subscribeRoute) == (e.Op == token.EQL), true
			}
		}
	case *ast.CallExpr:
		fn, ok := w.callee(e.Fun).(*types.Func)
		if !ok || depth > 3 {
			return false, false
		}
		decl := w.code.decls[fn]
		if decl == nil || decl.Recv != nil || len(decl.Body.List) != 1 {
			return false, false
		}
		ret, ok := decl.Body.List[0].(*ast.ReturnStmt)
		if !ok || len(ret.Results) != 1 {
			return false, false
		}
		params := map[types.Object]routeValue{}
		i := 0
		for _, field := range decl.Type.Params.List {
			for _, name := range field.Names {
				if i < len(e.Args) {
					params[w.code.info.Defs[name]] = w.value(e.Args[i], bound)
				}
				i++
			}
		}
		return w.onRoute(ret.Results[0], params, depth+1)
	}
	return false, false
}

func (w *routeWalk) value(expr ast.Expr, bound map[types.Object]routeValue) routeValue {
	switch e := ast.Unparen(expr).(type) {
	case *ast.Ident:
		obj := w.code.info.Uses[e]
		if v, ok := bound[obj]; ok {
			return v
		}
		return routeValue{request: w.requests[obj]}
	case *ast.SelectorExpr:
		if url, ok := e.X.(*ast.SelectorExpr); ok && e.Sel.Name == "Path" && url.Sel.Name == "URL" {
			return routeValue{path: w.value(url.X, bound).request}
		}
	}
	return routeValue{}
}

func (w *routeWalk) constantString(expr ast.Expr) (string, bool) {
	value := w.code.info.Types[expr].Value
	if value == nil || value.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(value), true
}

func (w *routeWalk) chain(write routeWrite) string {
	var hops []string
	for fn := write.in; fn != nil; fn = w.reached[fn].fn {
		hops = append(hops, fmt.Sprintf("%s (%s)", strings.ReplaceAll(fn.FullName(), "main.", ""), w.code.position(w.reached[fn].at)))
	}
	slices.Reverse(hops)
	return strings.Join(hops, " → ")
}

func (w *routeWalk) lines(write routeWrite, file string) map[int]bool {
	at := []token.Pos{write.at}
	callers := []*types.Func{write.in}
	seen := map[*types.Func]bool{}
	for len(callers) > 0 {
		fn := callers[0]
		callers = callers[1:]
		if fn == nil || seen[fn] {
			continue
		}
		seen[fn] = true
		for _, hop := range w.callers[fn] {
			at = append(at, hop.at)
			callers = append(callers, hop.fn)
		}
	}
	lines := map[int]bool{}
	for _, pos := range at {
		if p := w.code.fset.Position(pos); p.Filename == file {
			lines[p.Line] = true
		}
	}
	return lines
}

func (w *routeWalk) handlerOpening(t *testing.T) (file string, offset, line int, writer, request string) {
	t.Helper()
	for _, handler := range w.handlers {
		ast.Inspect(w.code.decls[handler], func(n ast.Node) bool {
			if file != "" {
				return false
			}
			var typ *ast.FuncType
			var body *ast.BlockStmt
			switch n := n.(type) {
			case *ast.FuncDecl:
				typ, body = n.Type, n.Body
			case *ast.FuncLit:
				typ, body = n.Type, n.Body
			default:
				return true
			}
			params := typ.Params.List
			if len(params) != 2 || len(params[0].Names) != 1 || len(params[1].Names) != 1 || !w.code.netHTTP(params[0].Type, "ResponseWriter") {
				return true
			}
			if star, ok := params[1].Type.(*ast.StarExpr); !ok || !w.code.netHTTP(star.X, "Request") {
				return true
			}
			p := w.code.fset.Position(body.Lbrace)
			file, offset, line, writer, request = p.Filename, p.Offset+1, p.Line, params[0].Names[0].Name, params[1].Names[0].Name
			return false
		})
		if file != "" {
			return file, offset, line, writer, request
		}
	}
	t.Fatalf("UNKNOWN: no handler of %s takes an http.ResponseWriter and an *http.Request, so the control has no handler to add a write to", subscribeRoute)
	return "", 0, 0, "", ""
}
