package api

import (
	"context"
	"embed"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"maps"
	"net/http"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

//go:embed capability_judge.go capability_judges_*.go rule_call.go decode_v2.go artifacts.go
var judgeBodySources embed.FS

type judgedBodyRoute struct {
	name   string
	route  apiRoute
	judged judgedRoute
}

func TestEachJudgeReadsTheBodyItsRouteDecodes(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	var routes []judgedBodyRoute
	for _, route := range rig.served.routes() {
		name := route.Method + " " + route.Pattern
		if declared, held := judgedRoutes[name]; held {
			routes = append(routes, judgedBodyRoute{name: name, route: route, judged: declared})
		}
	}
	if len(routes) == 0 {
		t.Fatal("no mounted route has a capability judge")
	}
	t.Run("reads", func(t *testing.T) {
		requireJudgedBodyReads(t, readJudgeBodySources(t), routes)
	})
	t.Run("asserts", func(t *testing.T) {
		requireJudgedBodyAsserts(t, rig, routes)
	})
}

func requireJudgedBodyAsserts(t *testing.T, rig *privateProjectRig, routes []judgedBodyRoute) {
	t.Helper()
	issue := rig.issue(t, brokerTestProject, "An issue whose routes the judges read", nil)
	document := emptyDocument(t, rig.handler, issue, "Judged notes").ID
	const path = "/api/v2/me/capability-checks"
	callers := map[string]func() *http.Request{
		"a person": func() *http.Request {
			return withPerson(brokerRequest(t, http.MethodPost, path, nil, "", ""), brokerTestPerson)
		},
		"a session's bearer token": func() *http.Request {
			return rig.caller.presenting(t, http.MethodPost, path, scopedToken, nil)
		},
	}
	for _, each := range routes {
		values := judgedStepPath(each.route.Pattern, issue, document)
		bodies := decodableBodies(each.route.Body)
		if len(bodies) == 0 {
			bodies = []any{nil}
		}
		for _, body := range bodies {
			what := "no body"
			if body != nil {
				what = "a body of " + reflect.TypeOf(body).String()
			}
			for who, request := range callers {
				decoded := &v2Request{}
				if body != nil {
					decoded = &v2Request{body: body, bodyRead: true, raw: []byte("{}")}
				}
				route := each.route
				step := ruleStep{route: &route, path: values, decoded: decoded}
				readJudgedBody(t, rig, request(), each.name+" with "+what+" from "+who, step, each.judged)
			}
		}
	}
}

func decodableBodies(body requestBody) []any {
	var bodies []any
	if body.Type != nil {
		bodies = append(bodies, reflect.Zero(reflect.TypeOf(body.Type)).Interface())
	}
	for _, arm := range body.Arms {
		bodies = append(bodies, reflect.Zero(reflect.TypeOf(arm)).Interface())
	}
	return bodies
}

func judgedStepPath(pattern, issue, document string) stepPath {
	values := stepPath{}
	segments := strings.Split(pattern, "/")
	for index, segment := range segments {
		if !strings.HasPrefix(segment, "{") {
			continue
		}
		name := strings.Trim(segment, "{}")
		switch {
		case name == "session_id":
			values[name] = brokerTestSession
		case name == "key" && segments[index-1] == "projects":
			values[name] = brokerTestProject
		case name == "key":
			values[name] = issue
		case segments[index-1] == "artifacts":
			values[name] = document
		default:
			values[name] = capabilityMissingID
		}
	}
	return values
}

func readJudgedBody(t *testing.T, rig *privateProjectRig, request *http.Request, what string, step ruleStep, declared judgedRoute) {
	t.Helper()
	ctx := context.Background()
	tx, err := rig.database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("%s: begin the check's transaction: %v", what, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	caller, err := rig.served.callerOf(request)
	if err != nil {
		t.Fatalf("%s: resolve the caller: %v", what, err)
	}
	if caller, err = caller.withViewer(ctx, tx); err != nil {
		t.Fatalf("%s: read the projects the caller reads: %v", what, err)
	}
	held := withHeldViewer(ctx, caller.viewer)
	defer func() {
		recovered := recover()
		if recovered == nil {
			return
		}
		var mismatch *runtime.TypeAssertionError
		if err, ok := recovered.(error); ok && errors.As(err, &mismatch) {
			t.Errorf("%s: the judge asserts a type the route's decoder does not make: %v", what, mismatch)
			return
		}
		t.Logf("%s: the judge panicked on a zero body: %v", what, recovered)
	}()
	_, _ = declared.judge(rig.served, held, tx, caller, step)
	if declared.bodyTargets != nil {
		_, _ = declared.bodyTargets(rig.served, held, tx, caller, step)
	}
}

type judgeBodySourceSet struct {
	files   *token.FileSet
	funcs   map[string]*ast.FuncDecl
	imports map[*ast.FuncDecl]map[string]bool
}

func readJudgeBodySources(t *testing.T) judgeBodySourceSet {
	t.Helper()
	names, err := fs.Glob(judgeBodySources, "*.go")
	if err != nil || len(names) == 0 {
		t.Fatalf("read the judges' files: %v, %d files", err, len(names))
	}
	sources := judgeBodySourceSet{files: token.NewFileSet(), funcs: map[string]*ast.FuncDecl{}, imports: map[*ast.FuncDecl]map[string]bool{}}
	for _, name := range names {
		source, err := judgeBodySources.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		file, err := parser.ParseFile(sources.files, name, source, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		imports := importNamesOf(file)
		for _, declared := range file.Decls {
			if fn, ok := declared.(*ast.FuncDecl); ok && fn.Body != nil {
				sources.funcs[declaredFuncKey(fn)] = fn
				sources.imports[fn] = imports
			}
		}
	}
	return sources
}

func importNamesOf(file *ast.File) map[string]bool {
	names := map[string]bool{}
	for _, imported := range file.Imports {
		if imported.Name != nil {
			names[imported.Name.Name] = true
			continue
		}
		path := strings.Split(strings.Trim(imported.Path.Value, `"`), "/")
		name := path[len(path)-1]
		if len(path) > 1 && len(name) > 1 && name[0] == 'v' && strings.Trim(name[1:], "0123456789") == "" {
			name = path[len(path)-2]
		}
		names[name] = true
	}
	return names
}

func declaredFuncKey(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	return typeNameOf(fn.Recv.List[0].Type) + "." + fn.Name.Name
}

func typeNameOf(expr ast.Expr) string {
	switch typed := expr.(type) {
	case *ast.StarExpr:
		return typeNameOf(typed.X)
	case *ast.Ident:
		return typed.Name
	case *ast.IndexExpr:
		return typeNameOf(typed.X)
	}
	return ""
}

func judgeFuncKey(fn any) string {
	name := runtime.FuncForPC(reflect.ValueOf(fn).Pointer()).Name()
	name = strings.TrimSuffix(name[strings.LastIndex(name, "/")+1:], "-fm")
	_, name, _ = strings.Cut(name, ".")
	receiver, method, isMethod := strings.Cut(name, ".")
	if !isMethod {
		return name
	}
	return strings.Trim(receiver, "(*)") + "." + method
}

var apiPackagePath = reflect.TypeOf(ruleStep{}).PkgPath()

func sourceTypeName(typ reflect.Type) string {
	if typ.Kind() == reflect.Pointer {
		return "*" + sourceTypeName(typ.Elem())
	}
	if typ.PkgPath() == apiPackagePath {
		return typ.Name()
	}
	return typ.String()
}

func (each judgedBodyRoute) declaredBodies() []string {
	var names []string
	for _, body := range decodableBodies(each.route.Body) {
		if name := sourceTypeName(reflect.TypeOf(body)); !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

func (each judgedBodyRoute) roots() []string {
	roots := []string{judgeFuncKey(each.judged.judge)}
	if each.judged.bodyTargets != nil {
		roots = append(roots, judgeFuncKey(each.judged.bodyTargets))
	}
	return roots
}

type judgedBodyRead struct {
	typ    string
	tested bool
	site   string
}

func requireJudgedBodyReads(t *testing.T, sources judgeBodySourceSet, routes []judgedBodyRoute) {
	t.Helper()
	reads := map[string][]judgedBodyRead{}
	declaredAt := map[string]map[string]bool{}
	for _, each := range routes {
		walk := &judgedBodyWalk{sources: sources, seen: map[string]bool{}}
		for _, root := range each.roots() {
			fn := sources.funcs[root]
			if fn == nil {
				t.Errorf("%s: its judge %s is in none of the files the test reads (judgeBodySources)", each.name, root)
				continue
			}
			walk.function(root, stepHoldersOf(fn))
		}
		for _, unresolved := range walk.unresolved {
			t.Errorf("%s: %s", each.name, unresolved)
		}
		reads[each.name] = walk.reads
		for _, read := range walk.reads {
			if declaredAt[read.site] == nil {
				declaredAt[read.site] = map[string]bool{}
			}
			for _, declared := range each.declaredBodies() {
				declaredAt[read.site][declared] = true
			}
		}
	}
	for _, each := range routes {
		declared := each.declaredBodies()
		read := map[string]bool{}
		for _, got := range reads[each.name] {
			read[got.typ] = true
			switch {
			case len(declared) == 0:
				t.Errorf("%s declares no body, and its judge reads one as %s at %s", each.name, got.typ, got.site)
			case slices.Contains(declared, got.typ):
			case got.tested && declaredAt[got.site][got.typ]:
			case got.tested:
				t.Errorf("%s: its judge tests its body for %s at %s, which no route that reaches that read declares; the route declares %v",
					each.name, got.typ, got.site, declared)
			default:
				t.Errorf("%s: its judge reads its body as %s at %s, and the route declares %v", each.name, got.typ, got.site, declared)
			}
		}
		if len(reads[each.name]) == 0 {
			if len(each.route.Body.Arms) > 0 {
				t.Errorf("%s decodes a union of %v, and its judge reads none of them", each.name, declared)
			}
			continue
		}
		for _, body := range declared {
			if !read[body] {
				t.Errorf("%s decodes %s, and its judge reads its body as no such value", each.name, body)
			}
		}
	}
}

type judgedBodyHolders struct {
	steps, decoded, bodies map[string]bool
}

func newJudgedBodyHolders() judgedBodyHolders {
	return judgedBodyHolders{steps: map[string]bool{}, decoded: map[string]bool{}, bodies: map[string]bool{}}
}

func stepHoldersOf(fn *ast.FuncDecl) judgedBodyHolders {
	holders := newJudgedBodyHolders()
	for _, field := range fn.Type.Params.List {
		for _, name := range field.Names {
			switch typeNameOf(field.Type) {
			case "ruleStep":
				holders.steps[name.Name] = true
			case "v2Request":
				holders.decoded[name.Name] = true
			}
		}
	}
	return holders
}

func (h judgedBodyHolders) signature() string {
	var parts []string
	for kind, names := range map[string]map[string]bool{"step": h.steps, "decoded": h.decoded, "body": h.bodies} {
		for name := range names {
			parts = append(parts, kind+":"+name)
		}
	}
	slices.Sort(parts)
	return strings.Join(parts, ",")
}

func (h judgedBodyHolders) empty() bool {
	return len(h.steps) == 0 && len(h.decoded) == 0 && len(h.bodies) == 0
}

func (h judgedBodyHolders) isStep(expr ast.Expr) bool {
	switch expr := ast.Unparen(expr).(type) {
	case *ast.Ident:
		return h.steps[expr.Name]
	case *ast.UnaryExpr:
		return expr.Op == token.AND && h.isStep(expr.X)
	case *ast.StarExpr:
		return h.isStep(expr.X)
	}
	return false
}

func (h judgedBodyHolders) isDecoded(expr ast.Expr) bool {
	switch expr := ast.Unparen(expr).(type) {
	case *ast.Ident:
		return h.decoded[expr.Name]
	case *ast.SelectorExpr:
		return expr.Sel.Name == "decoded" && h.isStep(expr.X)
	}
	return false
}

func (h judgedBodyHolders) isBody(expr ast.Expr) bool {
	switch expr := ast.Unparen(expr).(type) {
	case *ast.Ident:
		return h.bodies[expr.Name]
	case *ast.SelectorExpr:
		return expr.Sel.Name == "body" && h.isDecoded(expr.X)
	}
	return false
}

func (h judgedBodyHolders) holds(expr ast.Expr) bool {
	return h.isStep(expr) || h.isDecoded(expr) || h.isBody(expr)
}

func (h judgedBodyHolders) hand(name string, value ast.Expr) {
	switch {
	case name == "" || name == "_":
	case h.isStep(value):
		h.steps[name] = true
	case h.isDecoded(value):
		h.decoded[name] = true
	case h.isBody(value):
		h.bodies[name] = true
	}
}

type judgedBodyWalk struct {
	sources    judgeBodySourceSet
	seen       map[string]bool
	reads      []judgedBodyRead
	unresolved []string
}

func (w *judgedBodyWalk) function(key string, given judgedBodyHolders) {
	if w.seen[key+"|"+given.signature()] {
		return
	}
	w.seen[key+"|"+given.signature()] = true
	fn := w.sources.funcs[key]
	holders := judgedBodyHolders{steps: maps.Clone(given.steps), decoded: maps.Clone(given.decoded), bodies: maps.Clone(given.bodies)}
	locals := localNamesOf(fn)
	receiverType := ""
	if fn.Recv != nil && len(fn.Recv.List) > 0 {
		receiverType = typeNameOf(fn.Recv.List[0].Type)
	}
	tested := map[*ast.TypeAssertExpr]bool{}
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.AssignStmt:
			if len(node.Lhs) == 2 && len(node.Rhs) == 1 {
				if assert, ok := ast.Unparen(node.Rhs[0]).(*ast.TypeAssertExpr); ok && assert.Type != nil && holders.isBody(assert.X) {
					tested[assert] = true
					w.read(assert.Type, true, assert)
				}
			}
			if len(node.Lhs) == len(node.Rhs) {
				for index, lhs := range node.Lhs {
					if name, ok := lhs.(*ast.Ident); ok {
						holders.hand(name.Name, node.Rhs[index])
					}
				}
			}
		case *ast.TypeSwitchStmt:
			if assert := typeSwitchAssertOf(node); assert != nil && holders.isBody(assert.X) {
				tested[assert] = true
				for _, clause := range node.Body.List {
					for _, typ := range clause.(*ast.CaseClause).List {
						if ident, ok := typ.(*ast.Ident); !ok || ident.Name != "nil" {
							w.read(typ, true, assert)
						}
					}
				}
			}
		}
		return true
	})
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.TypeAssertExpr:
			if node.Type != nil && !tested[node] && holders.isBody(node.X) {
				w.read(node.Type, false, node)
			}
		case *ast.CallExpr:
			w.call(key, node, holders, locals, receiverType)
		}
		return true
	})
}

func (w *judgedBodyWalk) read(typ ast.Expr, tested bool, at ast.Node) {
	w.reads = append(w.reads, judgedBodyRead{typ: types.ExprString(typ), tested: tested, site: w.sources.files.Position(at.Pos()).String()})
}

func (w *judgedBodyWalk) call(caller string, call *ast.CallExpr, holders judgedBodyHolders, locals map[string]bool, receiverType string) {
	var key string
	var receiver ast.Expr
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		if locals[fun.Name] || types.Universe.Lookup(fun.Name) != nil {
			return
		}
		key = fun.Name
	case *ast.SelectorExpr:
		switch {
		case holders.isStep(fun.X):
			key, receiver = "ruleStep."+fun.Sel.Name, fun.X
		case holders.isDecoded(fun.X):
			key, receiver = "v2Request."+fun.Sel.Name, fun.X
		case receiverType != "" && isReceiverIdent(fun.X, w.sources.funcs[caller]):
			key = receiverType + "." + fun.Sel.Name
		case isImportIdent(fun.X, w.sources.imports[w.sources.funcs[caller]], locals):
			return
		}
	}
	passed := receiver != nil
	for _, arg := range call.Args {
		passed = passed || holders.holds(arg)
	}
	if !passed {
		return
	}
	fn := w.sources.funcs[key]
	if key == "" || fn == nil {
		w.unresolved = append(w.unresolved, w.sources.files.Position(call.Pos()).String()+": "+caller+" hands the step or its body to "+
			types.ExprString(call.Fun)+", which the test cannot find in the files it reads (judgeBodySources)")
		return
	}
	given := newJudgedBodyHolders()
	params := paramNamesOf(fn)
	for index, arg := range call.Args {
		if len(params) == 0 {
			break
		}
		given.handFrom(holders, params[min(index, len(params)-1)], arg)
	}
	if receiver != nil && fn.Recv != nil && len(fn.Recv.List) > 0 && len(fn.Recv.List[0].Names) > 0 {
		given.handFrom(holders, fn.Recv.List[0].Names[0].Name, receiver)
	}
	if !given.empty() {
		w.function(key, given)
	}
}

func (h judgedBodyHolders) handFrom(from judgedBodyHolders, name string, value ast.Expr) {
	switch {
	case name == "" || name == "_":
	case from.isStep(value):
		h.steps[name] = true
	case from.isDecoded(value):
		h.decoded[name] = true
	case from.isBody(value):
		h.bodies[name] = true
	}
}

func isReceiverIdent(expr ast.Expr, fn *ast.FuncDecl) bool {
	ident, ok := ast.Unparen(expr).(*ast.Ident)
	if !ok || fn == nil || fn.Recv == nil || len(fn.Recv.List) == 0 || len(fn.Recv.List[0].Names) == 0 {
		return false
	}
	return fn.Recv.List[0].Names[0].Name == ident.Name
}

func isImportIdent(expr ast.Expr, imports, locals map[string]bool) bool {
	ident, ok := ast.Unparen(expr).(*ast.Ident)
	return ok && imports[ident.Name] && !locals[ident.Name]
}

func typeSwitchAssertOf(node *ast.TypeSwitchStmt) *ast.TypeAssertExpr {
	var expr ast.Expr
	switch assign := node.Assign.(type) {
	case *ast.AssignStmt:
		if len(assign.Rhs) == 1 {
			expr = assign.Rhs[0]
		}
	case *ast.ExprStmt:
		expr = assign.X
	}
	if expr == nil {
		return nil
	}
	assert, _ := ast.Unparen(expr).(*ast.TypeAssertExpr)
	return assert
}

func paramNamesOf(fn *ast.FuncDecl) []string {
	var names []string
	for _, field := range fn.Type.Params.List {
		if len(field.Names) == 0 {
			names = append(names, "_")
		}
		for _, name := range field.Names {
			names = append(names, name.Name)
		}
	}
	return names
}

func localNamesOf(fn *ast.FuncDecl) map[string]bool {
	locals := map[string]bool{}
	ast.Inspect(fn, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.FuncType:
			for _, list := range []*ast.FieldList{node.Params, node.Results} {
				if list == nil {
					continue
				}
				for _, field := range list.List {
					for _, name := range field.Names {
						locals[name.Name] = true
					}
				}
			}
		case *ast.AssignStmt:
			if node.Tok == token.DEFINE {
				for _, lhs := range node.Lhs {
					if name, ok := lhs.(*ast.Ident); ok {
						locals[name.Name] = true
					}
				}
			}
		case *ast.ValueSpec:
			for _, name := range node.Names {
				locals[name.Name] = true
			}
		case *ast.RangeStmt:
			for _, bound := range []ast.Expr{node.Key, node.Value} {
				if name, ok := bound.(*ast.Ident); ok && node.Tok == token.DEFINE {
					locals[name.Name] = true
				}
			}
		}
		return true
	})
	return locals
}
