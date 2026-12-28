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

const apiDir = envoyDir + "/internal/cipher/api"

const approvalDir = envoyDir + "/internal/cipher/approval"

const varies = "(varies)"

var refusalWriters = map[string]string{"writeError": "", "writePageRefusal": "pageRefusal", "writeHoldRefusal": "holdRefusal", "writeHoldNoRow": "holdNoRow", "writeLifetimeRefusal": "lifetimeRefusal", "writeSuccessorRefusal": "successorRefusal", "writeSessionRefusal": "sessionRefusal", "writePolicyRefusal": "policyRefusal"}

var pageAnswerers = map[string]string{"WriteRateLimited": approvalDir}

// decisionRefusals are the methods that answer a per-request decision's own refusal body:
// ghrequest.Refusal.WriteHTTP(w, code), which the App-operations route and the proxy answer a
// policy refusal with. It takes the code alone and always answers 403, so the reference reads the
// code from the argument and the status from here. Without it the reference drops every refusal
// such a route answers, which reads as a route that cannot refuse.
var decisionRefusals = map[string]int{"WriteHTTP": http.StatusForbidden}

// decisionRefusalMessage is what the reference prints for a decision's refusal, whose body names
// its reason, the policies of that reason, the repositories and request type it read, and the
// revision it decided at, in place of a message.
const decisionRefusalMessage = "the policy refused the request; the body names the reason, the deciding policies and the revision"

type route struct {
	Method, Pattern string
	Wrapper         string
	Handler         string
	Dir             string
	Summary         string
	At              string
}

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
		if fun, isIdent := call.Fun.(*ast.Ident); isIdent && fun.Name == "bounded" {
			inner, isCall := call.Args[len(call.Args)-1].(*ast.CallExpr)
			if len(call.Args) != 2 || !isCall || len(inner.Args) == 0 {
				return nil, fmt.Errorf("%s: a bounded route's handler is bounded(bound, adapter((*server).handler))", src.at(row))
			}
			call = inner
		}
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

type authClass struct {
	Wrapper, Label, Doc string
	Refusals            []outcome
}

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
	"holdReadAuth":      "NATS writer hold operator or read-only Google caller",
}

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

type graph struct {
	src    *source
	funcs  funcTable
	pkgs   map[string]*source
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

func (g *graph) pages() bool { return g.src.dir != apiDir }

type siteKind int

const (
	siteError siteKind = iota
	siteSuccess
	siteCall
)

type site struct {
	kind      siteKind
	call      *ast.CallExpr
	callee    string
	dir       string
	sentinels []string
	bodyType  string
	respType  string
	query     string
	guards    []guard
	at        string
}

type guard struct {
	name string
	want bool
}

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
	params   []string
	sites    []site
	assigned map[string][]ast.Expr
	opaque   map[string]bool
	declared map[string]string
}

func (g *graph) collect(file *ast.File, body ast.Node, params *ast.FieldList) (funcInfo, error) {
	info := funcInfo{assigned: map[string][]ast.Expr{}, opaque: map[string]bool{}, declared: map[string]string{}}
	if params != nil {
		for _, field := range params.List {
			for _, n := range field.Names {
				info.params = append(info.params, n.Name)
			}
		}
	}
	locals := map[string]string{}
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
			case !g.pages() && decisionRefusals[fun.Sel.Name] != 0 && len(call.Args) == 2:
				s.kind = siteError
			case !g.pages() && pageAnswerers[fun.Sel.Name] != "":
				s.kind, s.callee, s.dir = siteCall, fun.Sel.Name, pageAnswerers[fun.Sel.Name]
			default:
				return true
			}
		default:
			return true
		}
		if s.kind == siteCall && s.callee != "" && s.dir == "" {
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

func isQueryCall(e ast.Expr) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "Query"
}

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
					return false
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

type outcome struct {
	Status   int
	Code     string
	Messages []string
	Query    string
	BodyType string
	RespType string
	Page     bool
	At       string
}

func (g *graph) resolve(info funcInfo, params map[string][]string, visiting map[string]bool) ([]outcome, error) {
	env := map[string][]string{}
	for name, values := range params {
		env[name] = values
	}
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
			continue
		}
		switch s.kind {
		case siteError:
			if sel, ok := s.call.Fun.(*ast.SelectorExpr); ok && len(s.call.Args) == 2 && decisionRefusals[sel.Sel.Name] != 0 {
				codes := g.eval(s.call.Args[1], env, nil)
				if len(codes) == 0 {
					return nil, fmt.Errorf("%s: cannot read this refusal's code", s.at)
				}
				for _, code := range codes {
					out = append(out, outcome{Status: decisionRefusals[sel.Sel.Name], Code: code, Messages: []string{decisionRefusalMessage}, At: s.at})
				}
				continue
			}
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
					continue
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
