package main

import (
	"fmt"
	"go/ast"
	"go/token"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// apiDir is the broker's HTTP package: routes_table.go's routes() lists every route, and each of
// its own handlers answers JSON through writeError, writePageRefusal and writeJSON. A route's
// handler may instead be a method of another of the broker's packages, such as the approval
// page's, which answers HTML pages and redirects through w.WriteHeader.
const apiDir = envoyDir + "/internal/cipher/api"

// approvalDir is the broker's approval page: it declares the methods serving the page's routes,
// and the one the API package calls to refuse a request before any route runs.
const approvalDir = envoyDir + "/internal/cipher/approval"

// varies stands in for a message refgen cannot spell out, such as a wrapped error's own text.
const varies = "(varies)"

// refusalWriters is each API function that answers a refusal, called (w, status, code, message,
// …), with the type of the body it answers when that body carries more than code and error. The
// NATS writer hold's routes answer every refusal through writeHoldRefusal, whose body names its
// code in error, as the operator's client reads it.
var refusalWriters = map[string]string{"writeError": "", "writePageRefusal": "pageRefusal", "writeHoldRefusal": "holdRefusal", "writeLifetimeRefusal": "lifetimeRefusal", "writeSuccessorRefusal": "successorRefusal", "writeSessionRefusal": "sessionRefusal"}

// pageAnswerers is each method of another of the broker's packages that answers a request the
// API package is serving, with the directory of the package declaring it. A table is needed
// because such a call's receiver is a field expression (s.deps.Approval), and refgen parses with
// go/ast and runs no type checker, so it cannot read the receiver's package from the expression.
var pageAnswerers = map[string]string{"WriteRateLimited": approvalDir}

type route struct {
	Method, Pattern string
	Wrapper         string // the adapter that fixes the route's authentication
	Handler         string // the method that serves it
	Dir             string // the package declaring Handler: apiDir for a *server method
	Summary         string // the comment above its row
	At              string
}

// readRoutes reads routes() from the route table, one row per route, refusing a row it cannot
// read or one with no comment above it.
func readRoutes(src *source, funcs funcTable) ([]route, error) {
	fn, err := funcs.decl("routes")
	switch {
	case err != nil:
		return nil, err
	case fn == nil:
		return nil, fmt.Errorf("%s declares no routes()", apiDir)
	}
	var table *ast.CompositeLit
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if ret, ok := n.(*ast.ReturnStmt); ok && len(ret.Results) == 1 {
			table, _ = ret.Results[0].(*ast.CompositeLit)
		}
		return table == nil
	})
	if table == nil {
		return nil, fmt.Errorf("%s: routes() does not return a composite literal", src.at(fn))
	}
	file := src.fileOf(fn)
	var out []route
	for _, elt := range table.Elts {
		row, ok := elt.(*ast.CompositeLit)
		if !ok || len(row.Elts) != 3 {
			return nil, fmt.Errorf("%s: a route row is {method, pattern, handler}", src.at(elt))
		}
		method, ok := row.Elts[0].(*ast.SelectorExpr)
		if !ok || !strings.HasPrefix(method.Sel.Name, "Method") {
			return nil, fmt.Errorf("%s: a route's method is an http.Method constant", src.at(row))
		}
		pattern, ok := strLit(row.Elts[1])
		if !ok {
			return nil, fmt.Errorf("%s: a route's pattern is a string literal", src.at(row))
		}
		call, ok := row.Elts[2].(*ast.CallExpr)
		if !ok || len(call.Args) == 0 {
			return nil, fmt.Errorf("%s: a route's handler is adapter((*server).handler) or adapter((*pkg.Type).handler)", src.at(row))
		}
		// A route bounded below wire.RequestDeadline wraps its adapter in bounded(bound,
		// adapter(…)), which sets how long the route may work and nothing else: the adapter inside
		// is what fixes its authentication and names its handler.
		if fun, isIdent := call.Fun.(*ast.Ident); isIdent && fun.Name == "bounded" {
			inner, isCall := call.Args[len(call.Args)-1].(*ast.CallExpr)
			if len(call.Args) != 2 || !isCall || len(inner.Args) == 0 {
				return nil, fmt.Errorf("%s: a bounded route's handler is bounded(bound, adapter((*server).handler))", src.at(row))
			}
			call = inner
		}
		// The handler is the adapter's last argument: the two account adapters, accountAuth and
		// introspectorAuth, take the power the row declares before it (routes_table.go), and every
		// other adapter takes the handler alone.
		wrapper, ok := call.Fun.(*ast.Ident)
		handler, ok2 := call.Args[len(call.Args)-1].(*ast.SelectorExpr)
		if !ok || !ok2 {
			return nil, fmt.Errorf("%s: a route's handler is adapter((*server).handler) or adapter((*pkg.Type).handler)", src.at(row))
		}
		dir, ok := handlerDir(file, handler)
		if !ok {
			return nil, fmt.Errorf("%s: a route's handler is a method of *server or of a type of one of the broker's own packages", src.at(row))
		}
		summary := src.commentAbove(file, src.line(row.Pos()))
		if summary == "" {
			return nil, fmt.Errorf("%s: route %s %s has no comment above it saying what it does", src.at(row), method.Sel.Name, pattern)
		}
		out = append(out, route{
			Method:  strings.ToUpper(strings.TrimPrefix(method.Sel.Name, "Method")),
			Pattern: pattern, Wrapper: wrapper.Name, Handler: handler.Sel.Name, Dir: dir,
			Summary: summary, At: src.at(row),
		})
	}
	return out, nil
}

// handlerDir is the package declaring a route's method expression: apiDir for (*server).name, and
// for (*pkg.Type).name the directory of pkg, which must be one of the broker's own packages.
func handlerDir(file *ast.File, handler *ast.SelectorExpr) (string, bool) {
	paren, ok := handler.X.(*ast.ParenExpr)
	if !ok {
		return "", false
	}
	star, ok := paren.X.(*ast.StarExpr)
	if !ok {
		return "", false
	}
	switch recv := star.X.(type) {
	case *ast.Ident:
		return apiDir, recv.Name == "server"
	case *ast.SelectorExpr:
		if pkg, ok := recv.X.(*ast.Ident); ok {
			return importDir(file, pkg.Name)
		}
	}
	return "", false
}

// authClass is one route adapter: the credential its routes need and the refusals
// server.authenticate answers for it, with those of the adapter's hold step (its routeHandler's
// hold), which server.handle runs after authenticate.
type authClass struct {
	Wrapper, Label, Doc string
	Refusals            []outcome
}

// credentialLabels names, for a reader, the credential each adapter accepts. refgen refuses an
// adapter missing here, so a new one cannot reach the page under its Go name.
var credentialLabels = map[string]string{
	"public":            "None",
	"sessionAuth":       "Session proof",
	"sessionEndAuth":    "Session proof, a held person's too",
	"renewAuth":         "Renewal session proof",
	"launcherAuth":      "Machine credential",
	"launcherEndAuth":   "Machine credential, a held person's too",
	"accountAuth":       "Caller ServiceAccount token",
	"accountScopedAuth": "Caller ServiceAccount token",
	"introspectorAuth":  "Caller ServiceAccount token, answered for its account",
	"serviceAuth":       "Service login ServiceAccount token",
	"edgeListenerAuth":  "Edge listener identity token",
	"signInAuth":        "Broker sign-in session",
	"operatorAuth":      "NATS writer hold operator's platform token",
}

// readAuthClasses reads each adapter a route uses: its doc comment, the routeAuth constant it
// builds its routeHandler with, and what authenticate's case for that constant can refuse; and,
// for an adapter that sets its routeHandler's hold to a method of the server, what that method
// can refuse.
func (g *graph) readAuthClasses(routes []route) ([]authClass, error) {
	authenticate, err := g.funcs.decl("authenticate")
	switch {
	case err != nil:
		return nil, err
	case authenticate == nil:
		return nil, fmt.Errorf("%s declares no authenticate", apiDir)
	}
	cases := map[string]*ast.CaseClause{}
	ast.Inspect(authenticate.Body, func(n ast.Node) bool {
		sw, ok := n.(*ast.SwitchStmt)
		if !ok {
			return true
		}
		if tag, ok := sw.Tag.(*ast.Ident); !ok || tag.Name != "auth" {
			return true
		}
		for _, stmt := range sw.Body.List {
			cc := stmt.(*ast.CaseClause)
			for _, e := range cc.List {
				if id, ok := e.(*ast.Ident); ok {
					cases[id.Name] = cc
				}
			}
		}
		return false
	})
	seen := map[string]bool{}
	var out []authClass
	for _, r := range routes {
		if seen[r.Wrapper] {
			continue
		}
		seen[r.Wrapper] = true
		fn, err := g.funcs.decl(r.Wrapper)
		switch {
		case err != nil:
			return nil, fmt.Errorf("%s: %w", r.At, err)
		case fn == nil:
			return nil, fmt.Errorf("%s: no adapter %s", r.At, r.Wrapper)
		}
		label, ok := credentialLabels[r.Wrapper]
		if !ok {
			return nil, fmt.Errorf("%s: adapter %s has no reader label in refgen's credentialLabels", r.At, r.Wrapper)
		}
		constant, holdStep := "", ""
		var holdErr error
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			kv, ok := n.(*ast.KeyValueExpr)
			if !ok {
				return true
			}
			switch key, _ := kv.Key.(*ast.Ident); {
			case key == nil:
			case key.Name == "auth":
				if v, ok := kv.Value.(*ast.Ident); ok {
					constant = v.Name
				}
			case key.Name == "hold":
				method, ok := kv.Value.(*ast.SelectorExpr)
				dir, server := "", false
				if ok {
					dir, server = handlerDir(g.src.fileOf(fn), method)
				}
				if !ok || !server || dir != apiDir {
					holdErr = fmt.Errorf("%s: %s's hold is %s, not a method expression (*server).name", g.src.at(kv), r.Wrapper, g.src.text(kv.Value))
					return false
				}
				holdStep = method.Sel.Name
			}
			return false
		})
		if holdErr != nil {
			return nil, holdErr
		}
		cc, ok := cases[constant]
		if !ok {
			return nil, fmt.Errorf("%s: authenticate has no case for %s, %s's authentication", g.src.at(authenticate), constant, r.Wrapper)
		}
		info, err := g.collect(g.src.fileOf(authenticate), &ast.BlockStmt{List: cc.Body}, authenticate.Type.Params)
		if err != nil {
			return nil, err
		}
		refusals, err := g.resolve(info, map[string][]string{}, map[string]bool{"authenticate": true})
		if err != nil {
			return nil, err
		}
		if holdStep != "" {
			held, err := g.stepRefusals(holdStep)
			if err != nil {
				return nil, fmt.Errorf("%s: %s's hold step: %w", r.At, r.Wrapper, err)
			}
			refusals = append(refusals, held...)
		}
		out = append(out, authClass{Wrapper: r.Wrapper, Label: label, Doc: prose(fn.Doc), Refusals: refusals})
	}
	return out, nil
}

// stepRefusals is everything the API package's method name can refuse, read as a handler is.
func (g *graph) stepRefusals(name string) ([]outcome, error) {
	fn, err := g.funcs.decl(name)
	switch {
	case err != nil:
		return nil, err
	case fn == nil:
		return nil, fmt.Errorf("%s declares no %s", apiDir, name)
	}
	info, err := g.collect(g.src.fileOf(fn), fn.Body, fn.Type.Params)
	if err != nil {
		return nil, err
	}
	return g.resolve(info, map[string][]string{}, map[string]bool{name: true})
}

// graph is one of the broker's packages' functions, read for what each one can answer: the API
// package's, or another's whose method serves a route.
type graph struct {
	src   *source
	funcs funcTable
	pkgs  map[string]*source // the broker's other packages, parsed on first use, by directory
	// graphs is the graph of each package a route's handler is declared in, by directory, shared
	// by every graph read from one tree.
	graphs map[string]*graph
}

func newGraph(root string) (*graph, error) {
	src, err := parseDir(root, apiDir)
	if err != nil {
		return nil, err
	}
	g := &graph{src: src, funcs: src.funcs(), pkgs: map[string]*source{}, graphs: map[string]*graph{}}
	g.graphs[apiDir] = g
	return g, nil
}

// in is the graph of the broker's package dir, read on first use.
func (g *graph) in(dir string) (*graph, error) {
	if other, ok := g.graphs[dir]; ok {
		return other, nil
	}
	src, err := g.pkg(dir)
	if err != nil {
		return nil, err
	}
	other := &graph{src: src, funcs: src.funcs(), pkgs: g.pkgs, graphs: g.graphs}
	g.graphs[dir] = other
	return other, nil
}

// pages reports whether the package answers HTML pages and redirects, as every package but the
// API's does: each status its handlers write through w.WriteHeader is an answer of its own,
// documented by status alone.
func (g *graph) pages() bool { return g.src.dir != apiDir }

type siteKind int

const (
	siteError   siteKind = iota // a refusalWriters call: writeError(w, status, code, message, …)
	siteSuccess                 // writeJSON(w, status, v) or w.WriteHeader(status)
	siteCall                    // a call to another function or method: this package's, or a pageAnswerers one
)

// site is one call that answers the request, or that leads to code that does.
type site struct {
	kind      siteKind
	call      *ast.CallExpr
	callee    string
	dir       string   // a pageAnswerers call's: the directory of the package declaring callee, "" for this one
	sentinels []string // the messages of the errors.Is targets of the case clause around it
	bodyType  string   // readJSON's, readCarriedBody's, readHoldBody's or readIntrospectionBatchBody's: the request body's type
	respType  string   // writeJSON's: the response body's type, "" when refgen cannot name it; a refusal writer's, the body it answers beyond code and error
	query     string   // r.URL.Query().Get's, or r.URL.Query()[name]'s for a repeated one: the query parameter
	guards    []guard  // the boolean conditions it runs under
	at        string
}

// guard is a condition a site runs under: the boolean variable name holds want.
type guard struct {
	name string
	want bool
}

// boolGuard reads cond as x or !x for a variable x: the variable, and the value it holds when cond
// is true.
func boolGuard(cond ast.Expr) (guard, bool) {
	switch c := cond.(type) {
	case *ast.Ident:
		return guard{c.Name, true}, true
	case *ast.ParenExpr:
		return boolGuard(c.X)
	case *ast.UnaryExpr:
		if id, ok := c.X.(*ast.Ident); ok && c.Op == token.NOT {
			return guard{id.Name, false}, true
		}
	}
	return guard{}, false
}

// siteGuards is every boolean guard the innermost node of stack runs under: the condition of each
// if around it (as written in its body, negated in its else), and the negated condition of each
// earlier if, in a block around it, whose body ends in a return, since running past that if means
// its body did not run.
func siteGuards(stack []ast.Node) []guard {
	var out []guard
	for i := 0; i+1 < len(stack); i++ {
		switch x := stack[i].(type) {
		case *ast.IfStmt:
			if g, ok := boolGuard(x.Cond); ok {
				switch stack[i+1] {
				case x.Body:
					out = append(out, g)
				case x.Else:
					out = append(out, guard{g.name, !g.want})
				}
			}
		case *ast.BlockStmt:
			for _, stmt := range x.List {
				if stmt == stack[i+1] {
					break
				}
				ifStmt, ok := stmt.(*ast.IfStmt)
				if !ok || ifStmt.Else != nil || len(ifStmt.Body.List) == 0 {
					continue
				}
				if _, returns := ifStmt.Body.List[len(ifStmt.Body.List)-1].(*ast.ReturnStmt); !returns {
					continue
				}
				if g, ok := boolGuard(ifStmt.Cond); ok {
					out = append(out, guard{g.name, !g.want})
				}
			}
		}
	}
	return out
}

// live reports whether a site can run under env: false when one of its guards' variables holds
// exactly one boolean, and not the one the guard needs. A variable of unknown, one some assignment
// of which refgen cannot read, can hold either, so no guard of it ends a site.
func live(guards []guard, env map[string][]string, unknown map[string]bool) bool {
	for _, g := range guards {
		if unknown[g.name] {
			continue
		}
		if v := env[g.name]; len(v) == 1 && (v[0] == "true" || v[0] == "false") && (v[0] == "true") != g.want {
			return false
		}
	}
	return true
}

type funcInfo struct {
	params []string
	sites  []site
	// assigned is every value each local variable is assigned, so a status chosen at run time
	// (status := http.StatusCreated; if … { status = http.StatusOK }) reads as both. A bool
	// declared with no value (var stale bool) is assigned false there, the value it holds until
	// an assignment, so one assigned only true elsewhere still reads as either.
	assigned map[string][]ast.Expr
	// opaque is each local variable a multi-value assignment sets (outcome, ended = p.decide(…)),
	// whose values refgen does not read.
	opaque map[string]bool
	// declared is each local variable declared with a type of another package, by name, as
	// pkg.Type, a pointer to one included (var none *identity.NoAccountError).
	declared map[string]string
}

// collect lists the sites in body, a function whose parameters are params, refusing a call of the
// package's own whose name more than one declaration shares (funcTable.decl).
func (g *graph) collect(file *ast.File, body ast.Node, params *ast.FieldList) (funcInfo, error) {
	info := funcInfo{assigned: map[string][]ast.Expr{}, opaque: map[string]bool{}, declared: map[string]string{}}
	if params != nil {
		for _, field := range params.List {
			for _, n := range field.Names {
				info.params = append(info.params, n.Name)
			}
		}
	}
	locals := map[string]string{} // var name -> declared type name
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.ValueSpec:
			if t := qualifiedType(x.Type); t != "" {
				for _, name := range x.Names {
					info.declared[name.Name] = t
				}
			}
			if t, ok := x.Type.(*ast.Ident); ok {
				for _, name := range x.Names {
					locals[name.Name] = t.Name
					if t.Name == "bool" && len(x.Values) == 0 {
						info.assigned[name.Name] = append(info.assigned[name.Name], ast.NewIdent("false"))
					}
				}
			}
		case *ast.AssignStmt:
			for i, lhs := range x.Lhs {
				id, ok := lhs.(*ast.Ident)
				switch {
				case !ok:
				case len(x.Lhs) == len(x.Rhs):
					info.assigned[id.Name] = append(info.assigned[id.Name], x.Rhs[i])
				default:
					info.opaque[id.Name] = true
				}
			}
		}
		return true
	})
	var err error
	var stack []ast.Node
	ast.Inspect(body, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		if err != nil {
			return false
		}
		stack = append(stack, n)
		// r.URL.Query()["name"] reads a query parameter a route takes more than once, which no Get
		// call names, so the route's page lists it from the index instead.
		if ix, ok := n.(*ast.IndexExpr); ok && isQueryCall(ix.X) {
			if name, ok := strLit(ix.Index); ok {
				info.sites = append(info.sites, site{
					kind: siteCall, call: ix.X.(*ast.CallExpr), query: name, at: g.src.at(ix),
					sentinels: g.caseSentinels(file, stack), guards: siteGuards(stack),
				})
			}
			return true
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		s := site{call: call, at: g.src.at(call)}
		switch fun := call.Fun.(type) {
		case *ast.Ident:
			refusalBody, refusal := refusalWriters[fun.Name]
			switch {
			case refusal && !g.pages():
				s.kind, s.respType = siteError, refusalBody
			case fun.Name == "writeJSON":
				s.kind = siteSuccess
				if len(call.Args) == 3 {
					s.respType = g.typeName(call.Args[2], info.assigned, locals)
				}
			case g.funcs.declares(fun.Name):
				s.kind, s.callee = siteCall, fun.Name
				if slices.Contains([]string{"readJSON", "readCarriedBody", "readHoldBody", "readIntrospectionBatchBody"}, fun.Name) && len(call.Args) > 2 {
					if u, ok := call.Args[2].(*ast.UnaryExpr); ok {
						if id, ok := u.X.(*ast.Ident); ok {
							s.bodyType = locals[id.Name]
						}
					}
				}
			default:
				return true
			}
		case *ast.SelectorExpr:
			switch {
			case fun.Sel.Name == "WriteHeader":
				s.kind = siteSuccess
			case fun.Sel.Name == "Get" && isQueryCall(fun.X) && len(call.Args) == 1:
				name, ok := strLit(call.Args[0])
				if !ok {
					return true
				}
				s.kind, s.callee, s.query = siteCall, "", name
			case g.funcs.declaresMethod(fun.Sel.Name):
				s.kind, s.callee = siteCall, fun.Sel.Name
			case !g.pages() && pageAnswerers[fun.Sel.Name] != "":
				s.kind, s.callee, s.dir = siteCall, fun.Sel.Name, pageAnswerers[fun.Sel.Name]
			default:
				return true
			}
		default:
			return true
		}
		if s.kind == siteCall && s.callee != "" && s.dir == "" {
			// A call of this package's own is refused here, before resolve follows any site of
			// the body, when its name is ambiguous: typeName reads a call's result type by name
			// as well, and the call it reads is one of the body's, which this refuses.
			if _, err = g.funcs.decl(s.callee); err != nil {
				err = fmt.Errorf("%s: %w", s.at, err)
				return true
			}
		}
		s.sentinels = g.caseSentinels(file, stack)
		s.guards = siteGuards(stack)
		info.sites = append(info.sites, s)
		return true
	})
	return info, err
}

// typeName is the package type e is a value of, when refgen can read it: a composite literal
// (or its address), a call to one of the package's functions with one named result, or a local
// variable declared with, or assigned, one of those. "" means it cannot.
func (g *graph) typeName(e ast.Expr, assigned map[string][]ast.Expr, locals map[string]string) string {
	switch x := e.(type) {
	case *ast.CompositeLit:
		if id, ok := x.Type.(*ast.Ident); ok {
			return id.Name
		}
	case *ast.UnaryExpr:
		if x.Op == token.AND {
			return g.typeName(x.X, assigned, locals)
		}
	case *ast.CallExpr:
		id, ok := x.Fun.(*ast.Ident)
		if !ok {
			return ""
		}
		// An ambiguous name reads as no function here: the call is one of the body's, and
		// collect refuses it.
		fn, _ := g.funcs.decl(id.Name)
		if fn == nil || fn.Recv != nil || fn.Type.Results == nil || len(fn.Type.Results.List) != 1 {
			return ""
		}
		if result, ok := fn.Type.Results.List[0].Type.(*ast.Ident); ok {
			return result.Name
		}
	case *ast.Ident:
		if t, ok := locals[x.Name]; ok {
			return t
		}
		if values := assigned[x.Name]; len(values) > 0 {
			return g.typeName(values[0], assigned, locals)
		}
	}
	return ""
}

// isQueryCall reports whether e is r.URL.Query().
func isQueryCall(e ast.Expr) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "Query"
}

// caseSentinels is the message of each errors.Is(err, X) target guarding the innermost case
// clause or if body in stack, where refgen can read X's declaration.
func (g *graph) caseSentinels(file *ast.File, stack []ast.Node) []string {
	for i := len(stack) - 1; i >= 0; i-- {
		var guards []ast.Expr
		switch x := stack[i].(type) {
		case *ast.CaseClause:
			guards = x.List
		case *ast.IfStmt:
			if i+1 >= len(stack) || stack[i+1] != x.Body {
				continue
			}
			guards = []ast.Expr{x.Cond}
		default:
			continue
		}
		var out []string
		for _, guard := range guards {
			ast.Inspect(guard, func(n ast.Node) bool {
				if not, ok := n.(*ast.UnaryExpr); ok && not.Op == token.NOT {
					return false // a negated errors.Is guards the other errors
				}
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) != 2 {
					return true
				}
				if sel, ok := call.Fun.(*ast.SelectorExpr); !ok || sel.Sel.Name != "Is" {
					return true
				}
				if text, ok := g.sentinel(file, call.Args[1]); ok {
					out = append(out, text)
				}
				return false
			})
		}
		return out
	}
	return nil
}

// sentinel reads the message of an error variable, or the text of a string constant
// (source.stringConst): one of this package's, or pkg.Name from one of the broker's own packages.
func (g *graph) sentinel(file *ast.File, e ast.Expr) (string, bool) {
	switch x := e.(type) {
	case *ast.Ident:
		return g.src.stringConst(x.Name)
	case *ast.SelectorExpr:
		pkg, ok := x.X.(*ast.Ident)
		if !ok {
			return "", false
		}
		dir, ok := importDir(file, pkg.Name)
		if !ok {
			return "", false
		}
		src, err := g.pkg(dir)
		if err != nil {
			return "", false
		}
		return src.stringConst(x.Sel.Name)
	}
	return "", false
}

// outcome is one answer a route can give.
type outcome struct {
	Status   int
	Code     string // "" for a success
	Messages []string
	Query    string // a query parameter the route reads
	BodyType string // the type its JSON request body decodes into
	RespType string // the type its JSON body encodes, "" for no body, or for a refusal whose body is only code and error
	Page     bool   // an answer of the broker's own pages: an HTML page, or a redirect
	At       string
}

// resolve lists every outcome of info, whose parameters env binds to the values a caller passed
// (each a set of candidates), following calls into the package's other functions and into a
// pageAnswerers method, which it reads in the graph of the package declaring it.
func (g *graph) resolve(info funcInfo, params map[string][]string, visiting map[string]bool) ([]outcome, error) {
	env := map[string][]string{}
	for name, values := range params {
		env[name] = values
	}
	// unknown is each local variable refgen cannot read every value of: one a multi-value
	// assignment sets, or one assigned an expression eval cannot read (decided = decided || made).
	unknown := map[string]bool{}
	for name := range info.opaque {
		if _, isParam := params[name]; !isParam {
			unknown[name] = true
		}
	}
	for name, exprs := range info.assigned {
		if _, isParam := params[name]; isParam {
			continue
		}
		for _, e := range exprs {
			values := g.eval(e, params, nil)
			if len(values) == 0 {
				unknown[name] = true
			}
			env[name] = union(env[name], values)
		}
	}
	var out []outcome
	for _, s := range info.sites {
		if !live(s.guards, env, unknown) {
			continue // a branch the caller's boolean argument never takes
		}
		switch s.kind {
		case siteError:
			if len(s.call.Args) < 4 {
				return nil, fmt.Errorf("%s: a refusal writer takes (w, status, code, message, …)", s.at)
			}
			statuses, err := statusCodes(g.eval(s.call.Args[1], env, nil), s.at)
			if err != nil {
				return nil, err
			}
			codes := g.eval(s.call.Args[2], env, nil)
			if len(statuses) == 0 || len(codes) == 0 {
				return nil, fmt.Errorf("%s: cannot read this refusal's status and code", s.at)
			}
			messages := g.eval(s.call.Args[3], env, s.sentinels)
			if len(messages) == 0 {
				reasons, err := g.providerReasons(info, s.call.Args[3])
				if err != nil {
					return nil, fmt.Errorf("%s: %w", s.at, err)
				}
				messages = reasons
			}
			if len(messages) == 0 {
				messages = []string{varies}
			}
			for _, status := range statuses {
				for _, code := range codes {
					out = append(out, outcome{Status: status, Code: code, Messages: messages, RespType: s.respType, At: s.at})
				}
			}
		case siteSuccess:
			arg := s.call.Args[0]
			if len(s.call.Args) == 3 {
				arg = s.call.Args[1]
			}
			statuses, err := statusCodes(g.eval(arg, env, nil), s.at)
			if err != nil {
				return nil, err
			}
			if len(statuses) == 0 {
				if _, isParam := paramIndex(info.params, arg); isParam {
					continue // a status passed in, as writeError's own WriteHeader takes it
				}
				return nil, fmt.Errorf("%s: cannot read this answer's status", s.at)
			}
			if fun, ok := s.call.Fun.(*ast.Ident); ok && fun.Name == "writeJSON" && s.respType == "" {
				return nil, fmt.Errorf("%s: cannot name this answer's body type; answer with one of the package's named response types", s.at)
			}
			if sel, ok := s.call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "WriteHeader" {
				if g.pages() {
					for _, status := range statuses {
						out = append(out, outcome{Status: status, Page: true, At: s.at})
					}
					continue
				}
				for _, status := range statuses {
					if status != http.StatusNoContent {
						return nil, fmt.Errorf("%s: answers %d through WriteHeader, which the page would document as having no body; answer a body with writeJSON, and no body with 204", s.at, status)
					}
				}
			}
			for _, status := range statuses {
				out = append(out, outcome{Status: status, RespType: s.respType, At: s.at})
			}
		case siteCall:
			if s.query != "" {
				out = append(out, outcome{Query: s.query, At: s.at})
				continue
			}
			if s.bodyType != "" {
				out = append(out, outcome{BodyType: s.bodyType, At: s.at})
			}
			if visiting[s.callee] {
				continue
			}
			cg := g
			if s.dir != "" {
				other, err := g.in(s.dir)
				if err != nil {
					return nil, err
				}
				if !other.funcs.declares(s.callee) {
					return nil, fmt.Errorf("%s: %s declares no %s, which pageAnswerers names", s.at, s.dir, s.callee)
				}
				cg = other
			}
			callee, err := cg.funcs.decl(s.callee)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", s.at, err)
			}
			calleeInfo, err := cg.collect(cg.src.fileOf(callee), callee.Body, callee.Type.Params)
			if err != nil {
				return nil, err
			}
			calleeEnv := map[string][]string{}
			for i, name := range calleeInfo.params {
				if i < len(s.call.Args) {
					calleeEnv[name] = g.eval(s.call.Args[i], env, s.sentinels)
				}
			}
			visiting[s.callee] = true
			got, err := cg.resolve(calleeInfo, calleeEnv, visiting)
			delete(visiting, s.callee)
			if err != nil {
				return nil, err
			}
			out = append(out, got...)
		}
	}
	return out, nil
}

// statusCodes reads each candidate status eval found for the call at at as a number.
func statusCodes(candidates []string, at string) ([]int, error) {
	out := make([]int, 0, len(candidates))
	for _, st := range candidates {
		status, err := strconv.Atoi(st)
		if err != nil {
			return nil, fmt.Errorf("%s: status %q is not a number", at, st)
		}
		out = append(out, status)
	}
	return out, nil
}

func paramIndex(params []string, e ast.Expr) (int, bool) {
	id, ok := e.(*ast.Ident)
	if !ok {
		return 0, false
	}
	for i, p := range params {
		if p == id.Name {
			return i, true
		}
	}
	return 0, false
}

// eval is every string e can be: a literal, true or false, a parameter's candidates, an
// http.Status constant's code, a string constant of another of the broker's packages (sentinel),
// a concatenation of those, err.Error() (the case clause's sentinel messages, or varies), or an
// fmt.Sprintf with its verbs shown as "…". Nil means e cannot be read.
func (g *graph) eval(e ast.Expr, env map[string][]string, sentinels []string) []string {
	switch x := e.(type) {
	case *ast.BasicLit:
		if s, ok := strLit(x); ok {
			return []string{s}
		}
		if x.Kind == token.INT {
			return []string{x.Value}
		}
	case *ast.Ident:
		if values, ok := env[x.Name]; ok {
			return values
		}
		if x.Name == "true" || x.Name == "false" {
			return []string{x.Name}
		}
	case *ast.ParenExpr:
		return g.eval(x.X, env, sentinels)
	case *ast.SelectorExpr:
		if pkg, ok := x.X.(*ast.Ident); ok && pkg.Name == "http" {
			if code, ok := httpStatus[x.Sel.Name]; ok {
				return []string{strconv.Itoa(code)}
			}
		}
		if text, ok := g.sentinel(g.src.fileOf(x), x); ok {
			return []string{text}
		}
	case *ast.BinaryExpr:
		if x.Op != token.ADD {
			return nil
		}
		left, right := g.eval(x.X, env, sentinels), g.eval(x.Y, env, sentinels)
		if len(left) == 0 {
			left = []string{"…"}
		}
		if len(right) == 0 {
			right = []string{"…"}
		}
		var out []string
		for _, l := range left {
			for _, r := range right {
				out = append(out, l+r)
			}
		}
		return out
	case *ast.CallExpr:
		sel, ok := x.Fun.(*ast.SelectorExpr)
		if !ok {
			return nil
		}
		if sel.Sel.Name == "Error" && len(x.Args) == 0 {
			if len(sentinels) > 0 {
				return sentinels
			}
			return []string{varies}
		}
		if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "fmt" && sel.Sel.Name == "Sprintf" && len(x.Args) > 0 {
			if format, ok := strLit(x.Args[0]); ok {
				return []string{formatVerbs.ReplaceAllString(format, "…")}
			}
		}
	}
	return nil
}

// handlerOutcomes is everything a route's handler can answer, with its authentication's
// refusals left to its auth class.
func (g *graph) handlerOutcomes(r route) ([]outcome, error) {
	hg, fn, err := g.handler(r)
	if err != nil {
		return nil, err
	}
	info, err := hg.collect(hg.src.fileOf(fn), fn.Body, fn.Type.Params)
	if err != nil {
		return nil, err
	}
	return hg.resolve(info, map[string][]string{}, map[string]bool{r.Handler: true})
}

// handler is r's handler and the graph of the package declaring it.
func (g *graph) handler(r route) (*graph, *ast.FuncDecl, error) {
	hg, err := g.in(r.Dir)
	if err != nil {
		return nil, nil, err
	}
	fn, err := hg.funcs.decl(r.Handler)
	switch {
	case err != nil:
		return nil, nil, fmt.Errorf("%s: %w", r.At, err)
	case fn == nil || fn.Recv == nil:
		return nil, nil, fmt.Errorf("%s: %s declares no method %s", r.At, r.Dir, r.Handler)
	}
	return hg, fn, nil
}

// refusals is the distinct error outcomes in outs, by code and then status.
func refusals(outs []outcome) []outcome {
	byKey := map[string]*outcome{}
	for _, o := range outs {
		if o.Code == "" {
			continue
		}
		key := o.Code + "\x00" + strconv.Itoa(o.Status)
		if prev, ok := byKey[key]; ok {
			prev.Messages = union(prev.Messages, o.Messages)
			continue
		}
		copied := o
		copied.Messages = union(nil, o.Messages)
		byKey[key] = &copied
	}
	out := make([]outcome, 0, len(byKey))
	for _, k := range sortedKeys(byKey) {
		out = append(out, *byKey[k])
	}
	return out
}

func union(a, b []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range append(append([]string{}, a...), b...) {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}
