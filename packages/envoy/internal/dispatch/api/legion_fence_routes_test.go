package api

//ci:reads packages/daemon/internal/dispatch/client.go daemonClientWriteRoutes (TestEveryWriteRouteIsBehindTheFence) parses the Legion daemon's client, runtime-relative to the repository root (repositoryRoot), for each write route it calls

// legion_fence_routes_test.go holds the Legion fence's first check over its class: every write
// route both versions mount runs behind the wrapper (fenceDaemonWrites), and every write route the
// Legion daemon's client calls is among the routes the wrapper fences.

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// fenceTestProject is the project whose Legion daemon the fence's tests write as, and
// fenceTestDaemon the session that daemon proves.
const (
	fenceTestProject = "FENCEA"
	fenceTestDaemon  = legionDaemonSessionPrefix + fenceTestProject
)

// fenceDaemonToken is the broker's answer for the token of project's Legion daemon bound to jkt:
// liveDaemonToken's shape, its session legion-daemon:<project> and its one project project.
func fenceDaemonToken(jkt, project string) ciphertoken.Introspection {
	token := liveDaemonToken(jkt)
	token.Session, token.Projects = legionDaemonSessionPrefix+project, []string{project}
	return token
}

// fenceRaiseRoutes are the two mounts of the raise (routeRow.RaisesFence), which the wrapper's
// comparison passes over: the raise's epoch is the value it would compare against.
var fenceRaiseRoutes = []string{
	"PUT /api/v1/projects/{key}/legion/fence",
	"PUT /api/v2/projects/{key}/legion/fence",
}

// fenceOuterRefusal is the code a layer outside the wrapper answers the FENCEA daemon's write to
// route with, read from the row's own declaration, and "" for a row whose outer layers let that
// write through to the wrapper. The scope gate (gateRouteScopes) runs outside the write block and
// refuses the first scope the credential lacks, and a daemon's token holds model.ScopeLegionStatus
// alone: a row whose OAuth scopes name any other scope, person or approve among them, is
// OAUTH_SCOPE_REQUIRED. Of the rest, a write that belongs to the deployment (scopeDeployment) is
// the project check's PROJECT_SCOPE_DEPLOYMENT: a daemon's token names its one project.
func fenceOuterRefusal(route apiRoute) string {
	switch {
	case slices.ContainsFunc(route.OAuthScopes, func(s string) bool { return s != model.ScopeLegionStatus }):
		return apicode.OAuthScopeRequired.Name()
	case route.Scope == scopeDeployment:
		return apicode.ProjectScopeDeployment.Name()
	}
	return ""
}

// fenceWalkPath is the path the FENCEA daemon's request to pattern takes: each wildcard filled with
// an object of fixture where the outer layers resolve one (the issue or the project a {key}
// names, and the object of the route's ProjectOf an {id} names), the daemon's own session for a
// {session_id}, and a value of the right form for every other.
func fenceWalkPath(route apiRoute, fixture projectFixture) string {
	segments := strings.Split(route.Pattern, "/")
	for index, segment := range segments {
		if !strings.HasPrefix(segment, "{") || !strings.HasSuffix(segment, "}") {
			continue
		}
		owner := ""
		if index > 0 {
			owner = segments[index-1]
		}
		value := "x"
		switch name := strings.TrimSuffix(segment[1:len(segment)-1], "..."); name {
		case "key":
			value = fixture.issue
			if owner == "projects" {
				value = fixture.key
			}
		case "id":
			switch route.ProjectOf {
			case projectPathArtifact:
				value = fixture.document
			case projectPathAsk:
				value = fixture.ask
			case projectPathComment:
				value = fixture.comment
			case projectPathMessage:
				value = fixture.message
			case projectPathResult:
				value = fixture.result
			default:
				value = "5f0e6a1c-7b2d-4c3e-9a8f-1d2c3b4a5e6f"
			}
		case "session_id":
			value = fenceTestDaemon
		case "slug":
			value = "notes"
		case "number", "attempt":
			value = "1"
		case "login":
			value = brokerTestPerson
		case "owner":
			value = "owner"
		case "repo":
			value = "repo"
		}
		segments[index] = url.PathEscape(value)
	}
	return strings.Join(segments, "/")
}

// TestEveryWriteRouteIsBehindTheFence walks every write route both versions mount, the test hooks
// in (served.routes()), each built into its own chain as register builds it (routeHandler) with
// its handler replaced by one that fails the test, and sends it the FENCEA daemon's write at
// Legion-Epoch FENCEA/1 while FENCEA's fence stands at 2, with an Idempotency-Key, on the daemon's
// own broker token (fenceDaemonToken), at a path naming FENCEA's objects and, for a session's
// rows, the daemon's own session. Each answers 409 STALE_EPOCH, runs no handler and stores no
// request_keys row, but:
//
//   - the two raise rows (fenceRaiseRoutes), sent a raise to 3 and no key, whose handler runs:
//     the comparison passes over them, and their caller check admits the project's daemon;
//   - the rows no daemon credential passes (fenceOuterRefusal, read from each row's declaration),
//     each answering its outer layer's own code; the walk must meet each of the two codes at least
//     once, or the derivation reads no row it was written for.
//
// It also reads the write routes the Legion daemon's client calls from its source
// (daemonClientWriteRoutes) and finds each among the routes the walk saw fenced. And it holds each
// write route the walk built to the fence's wrapper as routeHandler mounts it (server.fenceMounted,
// unmountedWrites), the rows an outer layer refuses a daemon first among them, whose answer alone
// cannot show the wrapper: with POST /api/v1/projects, such a row, left out of that record, the
// same comparison names it and it alone.
func TestEveryWriteRouteIsBehindTheFence(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{testHooks: true})
	caller := newBrokerCaller(t)
	const daemonToken = "the-fence-walk-daemon-token"
	rig.broker.Says(daemonToken, fenceDaemonToken(caller.jkt, fenceTestProject))
	fixture := seedCheckResult(t, rig, seedProject(t, rig, fenceTestProject, "Fence A"))
	if _, err := legion.RaiseFence(t.Context(), rig.database.Pool, fenceTestProject, 2, fenceTestDaemon, nil); err != nil {
		t.Fatalf("raise %s's fence to 2: %v", fenceTestProject, err)
	}

	routes := rig.served.routes()
	mounted := map[string]bool{}
	rig.served.fenceMounted = func(name string) { mounted[name] = true }
	fenced := map[string]bool{}
	answered := map[string]string{}
	keys := map[string]string{}
	raises, writes, refusedOutside := 0, 0, 0
	// outside counts the rows the walk meets that an outer layer refuses, by the code it answers.
	outside := map[string]int{}
	for index, route := range routes {
		if route.Method == http.MethodGet {
			continue
		}
		writes++
		name := route.Method + " " + route.Pattern
		raise := slices.Contains(fenceRaiseRoutes, name)
		ran := 0
		route.Handler = func(w http.ResponseWriter, _ *http.Request) {
			ran++
			if !raise {
				t.Errorf("%s ran its handler for the FENCEA daemon's write at epoch 1 under fence 2", name)
			}
			w.WriteHeader(http.StatusNoContent)
		}
		mux := http.NewServeMux()
		mux.HandleFunc(name, rig.served.routeHandler(route))
		body := json.RawMessage(`{}`)
		if raise {
			body = json.RawMessage(`{"epoch":3}`)
		}
		request := caller.presenting(t, route.Method, fenceWalkPath(route, fixture), daemonToken, body)
		request.Header.Set(contracts.LegionEpochHeader, fenceTestProject+"/1")
		if !raise {
			key := "fence-walk-" + strconv.Itoa(index)
			keys[key] = name
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
		}
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, request)
		var refusal refusalAnswer
		_ = json.Unmarshal(response.Body.Bytes(), &refusal)
		answered[name] = fmt.Sprintf("%d %s", response.Code, refusal.Code)
		outer := fenceOuterRefusal(route)
		switch {
		case raise:
			raises++
			if ran != 1 || response.Code != http.StatusNoContent {
				t.Errorf("%s, the raise, answered %d %s and ran its handler %d times, want its handler once: the comparison passes over the raise",
					name, response.Code, response.Body.String(), ran)
			}
		case outer != "":
			refusedOutside++
			outside[outer]++
			if refusal.Code != outer {
				t.Errorf("%s answered %d %s, want its outer layer's %s (fenceOuterRefusal: its row's class %q, OAuth scopes %v)",
					name, response.Code, response.Body.String(), outer, route.Scope, route.OAuthScopes)
			}
		default:
			if response.Code != http.StatusConflict || refusal.Code != contracts.StaleEpochCode {
				t.Errorf("%s answered %d %s, want 409 %s before its handler", name, response.Code, response.Body.String(), contracts.StaleEpochCode)
				continue
			}
			fenced[name] = true
		}
	}
	if raises != len(fenceRaiseRoutes) {
		t.Errorf("the walk met %d of the raise rows %v, want both mounted", raises, fenceRaiseRoutes)
	}
	for _, code := range []string{apicode.OAuthScopeRequired.Name(), apicode.ProjectScopeDeployment.Name()} {
		if outside[code] == 0 {
			t.Errorf("the walk met no write route whose outer layer answers %s (fenceOuterRefusal), want one at least", code)
		}
	}
	rows, err := rig.database.Pool.Query(context.Background(), `select idempotency_key from request_keys`)
	if err != nil {
		t.Fatalf("read the request keys: %v", err)
	}
	claimed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the request keys: %v", err)
	}
	for _, key := range claimed {
		if name, sent := keys[key]; sent {
			t.Errorf("%s stored a request_keys row (%s) for a write the fence refused", name, key)
		}
	}

	daemonRoutes := daemonClientWriteRoutes(t, routes)
	for _, route := range daemonRoutes {
		if !fenced[route.Name] {
			t.Errorf("the Legion daemon's client writes through %s, which answered the walk %s, want it fenced", route.Name, answered[route.Name])
		}
	}
	t.Logf("walked %d write routes: %d fenced, %d refused outside the wrapper %v, %d raise rows; the daemon's client calls %d of the fenced",
		writes, len(fenced), refusedOutside, outside, raises, len(daemonRoutes))
	if missing := unmountedWrites(routes, mounted); len(missing) > 0 {
		t.Errorf("routeHandler mounts the fence's wrapper on no chain of %v, want every write route's", missing)
	}
	// The comparison's own negative control, a row no daemon's write reaches the wrapper of.
	const outerRefused = "POST /api/v1/projects"
	if index := slices.IndexFunc(routes, func(route apiRoute) bool { return route.Method+" "+route.Pattern == outerRefused }); index < 0 ||
		fenceOuterRefusal(routes[index]) == "" {
		t.Errorf("%s is no mounted write route that an outer layer refuses a daemon first, which the control below needs", outerRefused)
	}
	withoutOne := maps.Clone(mounted)
	delete(withoutOne, outerRefused)
	if missing := unmountedWrites(routes, withoutOne); !slices.Equal(missing, []string{outerRefused}) {
		t.Errorf("with %s left out of the wrapper's mounts, the comparison names %v, want it alone", outerRefused, missing)
	}
}

// unmountedWrites names, in the order routes holds them, each write route of routes whose name
// mounted lacks: a route whose chain routeHandler built without the fence's wrapper.
func unmountedWrites(routes []apiRoute, mounted map[string]bool) []string {
	var missing []string
	for _, route := range routes {
		if name := route.Method + " " + route.Pattern; route.Method != http.MethodGet && !mounted[name] {
			missing = append(missing, name)
		}
	}
	return missing
}

// daemonClientSource is the Legion daemon's Dispatch client, relative to the repository root.
const daemonClientSource = "packages/daemon/internal/dispatch/client.go"

// The count of what daemonClientSource writes through today, which daemonClientWriteRoutes holds
// the client to, so a write route added to the client, or taken out of it, is seen here.
const (
	daemonClientWriteRouteCount = 15
	daemonClientWriteCallCount  = 18
)

// daemonClientTransports is the *HTTPClient methods through which the daemon's client sends a
// request, whose bodies forward their callers' method and path.
var daemonClientTransports = []string{"request", "requestKeyed", "call", "callKeyed"}

// daemonClientWriteRoute is one write route the Legion daemon's client calls: the mounted route
// that serves it, "<method> <pattern>", and how many concrete calls of the client's request,
// requestKeyed, call or callKeyed methods name it.
type daemonClientWriteRoute struct {
	Name  string
	Calls int
}

// wildcardSegment is one wildcard of a mux pattern, which a route the client's paths name is
// matched by: `{}` stands for any wildcard.
var wildcardSegment = regexp.MustCompile(`\{[^}]*\}`)

// daemonClientWriteRoutes is every write route the Legion daemon's client calls, read
// from its source (daemonClientSource) with go/parser rather than written out here: each call to
// c.request, c.requestKeyed, c.call or c.callKeyed with (ctx, http.Method<X>, <path>, …)
// whose X is not Get, its pattern built from the path's string literals, each other operand of
// the path standing for one wildcard ({}), and a query dropped. Each is the route of routes whose
// pattern matches it, sorted by name. The four transport methods' bodies take their method and
// path from their callers, so the walk skips them rather than count forwarding as an operation.
// It fails t on a call of any of the four methods whose method is no http.Method* name or whose
// path it cannot read, on a pattern no mounted route matches or that two match, and on a count of
// routes or of calls other than daemonClientWriteRouteCount and daemonClientWriteCallCount.
// TestEveryWriteRouteIsBehindTheFence finds each among the fenced routes, and a test of the
// commit-time check walks the same set.
func daemonClientWriteRoutes(t *testing.T, routes []apiRoute) []daemonClientWriteRoute {
	t.Helper()
	path := filepath.Join(repositoryRoot(t), daemonClientSource)
	fset := token.NewFileSet()
	// Object resolution ties a path held in a local variable to the statement that declares it
	// (clientPathExpression).
	file, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		t.Fatalf("parse the daemon's client: %v", err)
	}
	mounted := map[string][]string{}
	for _, route := range routes {
		shape := route.Method + " " + wildcardSegment.ReplaceAllString(route.Pattern, "{}")
		mounted[shape] = append(mounted[shape], route.Method+" "+route.Pattern)
	}
	calls := map[string]int{}
	total := 0
	ast.Inspect(file, func(node ast.Node) bool {
		if function, ok := node.(*ast.FuncDecl); ok && function.Recv != nil {
			if slices.Contains(daemonClientTransports, function.Name.Name) {
				// Transport implementations forward their callers' method and path.
				return false
			}
		}
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		name := selector.Sel.Name
		if !slices.Contains(daemonClientTransports, name) {
			return true
		}
		if receiver, ok := selector.X.(*ast.Ident); !ok || receiver.Name != "c" {
			return true
		}
		at := fset.Position(call.Pos())
		where := fmt.Sprintf("%s:%d", daemonClientSource, at.Line)
		if len(call.Args) < 3 {
			t.Errorf("%s: c.%s with %d arguments, want ctx, a method and a path", where, name, len(call.Args))
			return true
		}
		method, ok := httpMethodName(call.Args[1])
		if !ok {
			t.Errorf("%s: c.%s's method is no http.Method* name", where, name)
			return true
		}
		if method == http.MethodGet {
			return true
		}
		expression, ok := clientPathExpression(file, call.Args[2])
		if !ok {
			t.Errorf("%s: c.%s's %s path is a variable that is not declared once by := and never assigned again", where, name, method)
			return true
		}
		pattern, ok := clientPathPattern(expression)
		if !ok {
			t.Errorf("%s: c.%s's %s path is no concatenation of string literals and operands, starting with a literal", where, name, method)
			return true
		}
		names := mounted[method+" "+pattern]
		if len(names) != 1 {
			t.Errorf("%s: the client's %s %s is served by the mounted routes %v, want one", where, method, pattern, names)
			return true
		}
		calls[names[0]]++
		total++
		return true
	})
	written := make([]daemonClientWriteRoute, 0, len(calls))
	for _, name := range slices.Sorted(maps.Keys(calls)) {
		written = append(written, daemonClientWriteRoute{Name: name, Calls: calls[name]})
	}
	if len(written) != daemonClientWriteRouteCount || total != daemonClientWriteCallCount {
		t.Errorf("the daemon's client writes through %d routes at %d operation call sites (request/requestKeyed/call/callKeyed), want %d at %d: %v",
			len(written), total, daemonClientWriteRouteCount, daemonClientWriteCallCount, written)
	}
	return written
}

// httpMethodName is the method an http.Method<X> selector names, upper-cased as net/http spells
// it, and false for any other expression.
func httpMethodName(expression ast.Expr) (string, bool) {
	selector, ok := ast.Unparen(expression).(*ast.SelectorExpr)
	if !ok || !strings.HasPrefix(selector.Sel.Name, "Method") {
		return "", false
	}
	if pkg, ok := selector.X.(*ast.Ident); !ok || pkg.Name != "http" {
		return "", false
	}
	return strings.ToUpper(strings.TrimPrefix(selector.Sel.Name, "Method")), true
}

// clientPathExpression is the expression a path argument of c.request, c.requestKeyed, c.call or
// c.callKeyed stands for: the argument itself, or, for a local variable, the expression its one :=
// declaration gives it. It is false for a variable declared otherwise, or assigned again anywhere
// in file, whose value at the call the declaration does not say.
func clientPathExpression(file *ast.File, argument ast.Expr) (ast.Expr, bool) {
	ident, ok := ast.Unparen(argument).(*ast.Ident)
	if !ok {
		return argument, true
	}
	if ident.Obj == nil || ident.Obj.Kind != ast.Var {
		return nil, false
	}
	declared, ok := ident.Obj.Decl.(*ast.AssignStmt)
	if !ok || declared.Tok != token.DEFINE || len(declared.Lhs) != len(declared.Rhs) {
		return nil, false
	}
	var value ast.Expr
	for index, left := range declared.Lhs {
		if name, ok := left.(*ast.Ident); ok && name.Obj == ident.Obj {
			value = declared.Rhs[index]
		}
	}
	reassigned := false
	ast.Inspect(file, func(node ast.Node) bool {
		assign, ok := node.(*ast.AssignStmt)
		if !ok || assign == declared {
			return true
		}
		for _, left := range assign.Lhs {
			if name, ok := left.(*ast.Ident); ok && name.Obj == ident.Obj {
				reassigned = true
			}
		}
		return true
	})
	return value, value != nil && !reassigned
}

// clientPathPattern is the pattern a path expression of the client builds: its string literals as
// written and each other operand of the + chain as one wildcard ({}), up to a query's ?. It is
// false for a path that is no + chain of operands whose first is a string literal.
func clientPathPattern(expression ast.Expr) (string, bool) {
	var operands []ast.Expr
	var flatten func(ast.Expr)
	flatten = func(expression ast.Expr) {
		if binary, ok := ast.Unparen(expression).(*ast.BinaryExpr); ok && binary.Op == token.ADD {
			flatten(binary.X)
			flatten(binary.Y)
			return
		}
		operands = append(operands, ast.Unparen(expression))
	}
	flatten(expression)
	var pattern strings.Builder
	for index, operand := range operands {
		literal, ok := operand.(*ast.BasicLit)
		if !ok || literal.Kind != token.STRING {
			if index == 0 {
				return "", false
			}
			pattern.WriteString("{}")
			continue
		}
		text, err := strconv.Unquote(literal.Value)
		if err != nil {
			return "", false
		}
		pattern.WriteString(text)
	}
	built, _, _ := strings.Cut(pattern.String(), "?")
	return built, strings.HasPrefix(built, "/")
}
