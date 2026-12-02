package api

//ci:reads packages/daemon/internal/dispatch/client.go daemonClientWriteRoutes (TestEveryWriteRouteIsBehindTheFence) parses the Legion daemon's client, runtime-relative to the repository root (repositoryRoot), for each write route it calls

// legion_fence_routes_test.go holds the Legion fence's first check over its class (R1 of
// dispatch://INFRA-7307, plan C1, C2, C13): every write route both versions mount runs behind the
// wrapper (fenceDaemonWrites), and every write route the Legion daemon's client calls is among
// the routes the wrapper fences.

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

// fenceTestProject is the project whose Legion daemon the fence's tests write as (the plan's P),
// and fenceTestDaemon the session that daemon proves.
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

// The two codes an outer layer answers the FENCEA daemon's write with on a route no credential of
// a project's daemon passes (fenceOuterRefusals).
var (
	// fenceOuterDeployment is the project check's refusal of a write that belongs to the
	// deployment (scopeDeployment): a daemon's token names its one project.
	fenceOuterDeployment = apicode.ProjectScopeDeployment.Name()
	// fenceOuterScope is the scope gate's refusal of a route whose OAuth scopes name person,
	// approve or another scope the broker grants no daemon's token (gateRouteScopes), which holds
	// legion-status alone: the person-only and approve-only rows.
	fenceOuterScope = apicode.OAuthScopeRequired.Name()
)

// fenceOuterRefusals are the write routes no credential of a project's Legion daemon passes, each
// with the code the layer outside the wrapper answers the FENCEA daemon's write with
// (fenceOuterDeployment, fenceOuterScope), read from the walk's answers and held to the row's own
// columns. TestEveryWriteRouteIsBehindTheFence fails when one of them answers another code, the
// fence's own included, when its row's class or OAuth scopes no longer say why, and when one is no
// longer mounted.
var fenceOuterRefusals = map[string]string{
	"DELETE /api/v1/delivery/session-groups/{id}":   fenceOuterDeployment,
	"DELETE /api/v1/priorities/{id}":                fenceOuterDeployment,
	"DELETE /api/v1/projects/{key}/legion/daemon":   fenceOuterDeployment,
	"DELETE /api/v2/priorities/{id}":                fenceOuterDeployment,
	"DELETE /api/v2/projects/{key}/legion/daemon":   fenceOuterDeployment,
	"DELETE /api/v2/session-groups/{id}":            fenceOuterDeployment,
	"PATCH /api/v1/delivery/session-groups/{id}":    fenceOuterDeployment,
	"PATCH /api/v1/priorities/{id}":                 fenceOuterDeployment,
	"PATCH /api/v2/priorities/{id}":                 fenceOuterDeployment,
	"PATCH /api/v2/session-groups/{id}":             fenceOuterDeployment,
	"POST /api/v1/artifacts/_test/quiesce":          fenceOuterDeployment,
	"POST /api/v1/delivery/session-groups":          fenceOuterDeployment,
	"POST /api/v1/deploys":                          fenceOuterDeployment,
	"POST /api/v1/live/_test/disconnect":            fenceOuterDeployment,
	"POST /api/v1/live/_test/rotate":                fenceOuterDeployment,
	"POST /api/v1/priorities":                       fenceOuterDeployment,
	"POST /api/v1/projects":                         fenceOuterDeployment,
	"POST /api/v1/settings/new-issue/_test":         fenceOuterDeployment,
	"POST /api/v1/writes/_test/slow":                fenceOuterDeployment,
	"POST /api/v2/_test/artifacts/quiesce":          fenceOuterDeployment,
	"POST /api/v2/_test/live/disconnect":            fenceOuterDeployment,
	"POST /api/v2/_test/live/rotate":                fenceOuterDeployment,
	"POST /api/v2/_test/settings/new-issue":         fenceOuterDeployment,
	"POST /api/v2/_test/writes/slow":                fenceOuterDeployment,
	"POST /api/v2/deploys":                          fenceOuterDeployment,
	"POST /api/v2/priorities":                       fenceOuterDeployment,
	"POST /api/v2/projects":                         fenceOuterDeployment,
	"POST /api/v2/session-groups":                   fenceOuterDeployment,
	"PUT /api/v1/projects/{key}/default-repository": fenceOuterDeployment,
	"PUT /api/v1/projects/{key}/legion/daemon":      fenceOuterDeployment,
	"PUT /api/v1/settings/delivery":                 fenceOuterDeployment,
	"PUT /api/v2/projects/{key}/legion/daemon":      fenceOuterDeployment,
	"PUT /api/v2/settings/delivery":                 fenceOuterDeployment,

	"DELETE /api/v1/artifacts/{id}":                             fenceOuterScope,
	"DELETE /api/v1/artifacts/{id}/subscribers/{session_id}":    fenceOuterScope,
	"DELETE /api/v1/issues/{key}/subscribers/{session_id}":      fenceOuterScope,
	"DELETE /api/v1/me/agent-tokens/{id}":                       fenceOuterScope,
	"DELETE /api/v1/me/asks/{id}/snooze":                        fenceOuterScope,
	"DELETE /api/v1/projects/{key}/proven-sessions":             fenceOuterScope,
	"DELETE /api/v1/projects/{key}/spec-sources/{owner}/{repo}": fenceOuterScope,
	"DELETE /api/v2/artifacts/{id}":                             fenceOuterScope,
	"DELETE /api/v2/artifacts/{id}/subscribers/{session_id}":    fenceOuterScope,
	"DELETE /api/v2/credential-grants/{id}":                     fenceOuterScope,
	"DELETE /api/v2/issues/{key}/subscribers/{session_id}":      fenceOuterScope,
	"DELETE /api/v2/machine-logins/{id}":                        fenceOuterScope,
	"DELETE /api/v2/me/agent-tokens/{id}":                       fenceOuterScope,
	"DELETE /api/v2/me/signins/{id}":                            fenceOuterScope,
	"PATCH /api/v1/artifacts/{id}":                              fenceOuterScope,
	"PATCH /api/v1/me/agent-tokens/{id}":                        fenceOuterScope,
	"PATCH /api/v2/artifacts/{id}":                              fenceOuterScope,
	"PATCH /api/v2/me/agent-tokens/{id}":                        fenceOuterScope,
	"PATCH /api/v2/me/marks":                                    fenceOuterScope,
	"PATCH /api/v2/me/marks/{kind}/{id}":                        fenceOuterScope,
	"POST /api/v1/agents/{session_id}/messages":                 fenceOuterScope,
	"POST /api/v1/agents/{session_id}/stream/_test/publish":     fenceOuterScope,
	"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep":        fenceOuterScope,
	"POST /api/v1/artifacts/{id}/rebuild":                       fenceOuterScope,
	"POST /api/v1/artifacts/{id}/reviews":                       fenceOuterScope,
	"POST /api/v1/artifacts/{id}/versions/{number}/reviews":     fenceOuterScope,
	"POST /api/v1/asks/{id}/answer":                             fenceOuterScope,
	"POST /api/v1/asks/{id}/decline":                            fenceOuterScope,
	"POST /api/v1/broadcasts":                                   fenceOuterScope,
	"POST /api/v1/comments/{id}/accept":                         fenceOuterScope,
	"POST /api/v1/comments/{id}/reject":                         fenceOuterScope,
	"POST /api/v1/comments/{id}/reopen":                         fenceOuterScope,
	"POST /api/v1/credential-grants/{id}/revoke":                fenceOuterScope,
	"POST /api/v1/credential-requests/machine-lookup":           fenceOuterScope,
	"POST /api/v1/credential-requests/{id}/approve":             fenceOuterScope,
	"POST /api/v1/credential-requests/{id}/deny":                fenceOuterScope,
	"POST /api/v1/credential-requests/{id}/dismiss":             fenceOuterScope,
	"POST /api/v1/machine-logins/{id}/revoke":                   fenceOuterScope,
	"POST /api/v1/me/agent-tokens":                              fenceOuterScope,
	"POST /api/v1/me/inbox/dismiss":                             fenceOuterScope,
	"POST /api/v1/me/inbox/read":                                fenceOuterScope,
	"POST /api/v1/signins/{id}/revoke":                          fenceOuterScope,
	"POST /api/v2/_test/agents/{session_id}/stream/publish":     fenceOuterScope,
	"POST /api/v2/agents/{session_id}/messages":                 fenceOuterScope,
	"POST /api/v2/artifacts/{id}/rebuilds":                      fenceOuterScope,
	"POST /api/v2/artifacts/{id}/reviews":                       fenceOuterScope,
	"POST /api/v2/broadcasts":                                   fenceOuterScope,
	"POST /api/v2/machine-login-lookups":                        fenceOuterScope,
	"POST /api/v2/me/agent-tokens":                              fenceOuterScope,
	"PUT /api/v1/asks/{id}/asked-of":                            fenceOuterScope,
	"PUT /api/v1/me/agents/{session_id}/state":                  fenceOuterScope,
	"PUT /api/v1/me/asks/{id}/snooze":                           fenceOuterScope,
	"PUT /api/v1/me/documents/{id}/read":                        fenceOuterScope,
	"PUT /api/v1/me/issues/{key}/state":                         fenceOuterScope,
	"PUT /api/v1/me/threads/{id}/read":                          fenceOuterScope,
	"PUT /api/v1/projects/{key}/default-assignee":               fenceOuterScope,
	"PUT /api/v2/credential-requests/{id}/state":                fenceOuterScope,
	"PUT /api/v2/issues/{key}/decisions/{block_id}/state":       fenceOuterScope,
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
//   - the rows no daemon credential passes (fenceOuterRefusals), each answering its outer layer's
//     own code.
//
// It also reads the write routes the Legion daemon's client calls from its source
// (daemonClientWriteRoutes) and finds each among the routes the walk saw fenced.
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
	fenced := map[string]bool{}
	answered := map[string]string{}
	keys := map[string]string{}
	raises, writes := 0, 0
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
		outer, listed := fenceOuterRefusals[name]
		switch {
		case raise:
			raises++
			if ran != 1 || response.Code != http.StatusNoContent {
				t.Errorf("%s, the raise, answered %d %s and ran its handler %d times, want its handler once: the comparison passes over the raise",
					name, response.Code, response.Body.String(), ran)
			}
		case listed:
			if refusal.Code != outer {
				t.Errorf("%s answered %d %s, want its outer layer's %s (fenceOuterRefusals)", name, response.Code, response.Body.String(), outer)
			}
			// The row's own columns say why no daemon's credential passes it.
			daemonScoped := !slices.ContainsFunc(route.OAuthScopes, func(scope string) bool { return scope != model.ScopeLegionStatus })
			if (outer == fenceOuterDeployment && route.Scope != scopeDeployment) || (outer == fenceOuterScope && daemonScoped) {
				t.Errorf("%s is listed as refused %s, and its row's class %q and OAuth scopes %v do not say so", name, outer, route.Scope, route.OAuthScopes)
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
	for _, name := range slices.Sorted(maps.Keys(fenceOuterRefusals)) {
		if _, met := answered[name]; !met {
			t.Errorf("fenceOuterRefusals names %s, which is no write route the server mounts", name)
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
	t.Logf("walked %d write routes: %d fenced, %d refused outside the wrapper, %d raise rows; the daemon's client calls %d of the fenced",
		writes, len(fenced), len(fenceOuterRefusals), raises, len(daemonRoutes))
}

// daemonClientSource is the Legion daemon's Dispatch client, relative to the repository root.
const daemonClientSource = "packages/daemon/internal/dispatch/client.go"

// The count of what daemonClientSource writes through today, which daemonClientWriteRoutes holds
// the client to, so a write route added to the client, or taken out of it, is seen here.
const (
	daemonClientWriteRouteCount = 11
	daemonClientWriteCallCount  = 12
)

// daemonClientWriteRoute is one write route the Legion daemon's client calls: the route a
// mounted /api/v1 route serves it at, "<method> <pattern>", and how many calls of the client's
// own request method name it.
type daemonClientWriteRoute struct {
	Name  string
	Calls int
}

// wildcardSegment is one wildcard of a mux pattern, which a route the client's paths name is
// matched by: `{}` stands for any wildcard.
var wildcardSegment = regexp.MustCompile(`\{[^}]*\}`)

// daemonClientWriteRoutes is every write route the Legion daemon's client calls (plan C13), read
// from its source (daemonClientSource) with go/parser rather than written out here: each call
// c.request(ctx, http.Method<X>, <path>, …) whose X is not Get, its pattern built from the path's
// string literals, each other operand of the path standing for one wildcard ({}), and a query
// dropped. Each is the /api/v1 route of routes whose pattern matches it, sorted by name. It fails
// t on a call of c.request whose method is no http.Method* name or whose path it cannot read, on a
// pattern no mounted /api/v1 route matches or that two match, and on a count of routes or of calls
// other than daemonClientWriteRouteCount and daemonClientWriteCallCount.
// TestEveryWriteRouteIsBehindTheFence finds each among the fenced routes, and a test of the
// commit-time check walks the same set.
func daemonClientWriteRoutes(t *testing.T, routes []apiRoute) []daemonClientWriteRoute {
	t.Helper()
	path := filepath.Join(repositoryRoot(t), daemonClientSource)
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse the daemon's client: %v", err)
	}
	mounted := map[string][]string{}
	for _, route := range routes {
		if route.Version == apiV1 {
			shape := route.Method + " " + wildcardSegment.ReplaceAllString(route.Pattern, "{}")
			mounted[shape] = append(mounted[shape], route.Method+" "+route.Pattern)
		}
	}
	calls := map[string]int{}
	total := 0
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || selector.Sel.Name != "request" {
			return true
		}
		if receiver, ok := selector.X.(*ast.Ident); !ok || receiver.Name != "c" {
			return true
		}
		at := fset.Position(call.Pos())
		where := fmt.Sprintf("%s:%d", daemonClientSource, at.Line)
		if len(call.Args) < 3 {
			t.Errorf("%s: c.request with %d arguments, want ctx, a method and a path", where, len(call.Args))
			return true
		}
		method, ok := httpMethodName(call.Args[1])
		if !ok {
			t.Errorf("%s: c.request's method is no http.Method* name", where)
			return true
		}
		if method == http.MethodGet {
			return true
		}
		pattern, ok := clientPathPattern(call.Args[2])
		if !ok {
			t.Errorf("%s: c.request's %s path is no concatenation of string literals and operands, starting with a literal", where, method)
			return true
		}
		names := mounted[method+" "+pattern]
		if len(names) != 1 {
			t.Errorf("%s: the client's %s %s is served by the mounted /api/v1 routes %v, want one", where, method, pattern, names)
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
		t.Errorf("the daemon's client writes through %d routes at %d call sites, want %d at %d: %v",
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
