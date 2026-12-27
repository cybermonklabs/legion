package api

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	"github.com/sjawhar/envoy/internal/lint/daemonclient"
	"github.com/sjawhar/envoy/internal/lint/fencewrite"
	"github.com/sjawhar/envoy/testcheckout"
)

const (
	fenceTestProject = "FENCEA"
	fenceTestDaemon  = legionDaemonSessionPrefix + fenceTestProject
)

func fenceDaemonToken(jkt, project string) ciphertoken.Introspection {
	token := liveDaemonToken(jkt)
	token.Session, token.Projects = legionDaemonSessionPrefix+project, []string{project}
	return token
}

var fenceRaiseRoutes = []string{
	"PUT /api/v1/projects/{key}/legion/fence",
	"PUT /api/v2/projects/{key}/legion/fence",
}

func fenceOuterRefusal(route apiRoute) string {
	switch fencewrite.OuterRefusal(fenceRoute(route)) {
	case fencewrite.BrowserGate:
		return apicode.BrowserSignInRequired.Name()
	case fencewrite.ScopeGate:
		return apicode.OAuthScopeRequired.Name()
	case fencewrite.ProjectCheck:
		return apicode.ProjectScopeDeployment.Name()
	}
	return ""
}

func fenceRoute(route apiRoute) fencewrite.Route {
	facts := route.Caller.Kind.facts()
	daemon := model.Actor{Kind: "session", ID: fenceTestDaemon, Proven: true,
		Credential: &model.Credential{Session: fenceTestDaemon, Scopes: []string{model.ScopeLegionStatus}}}
	browser := false
	for _, refuses := range []func(*server, *http.Request, model.Actor, bool) bool{facts.scopeRefuses, facts.refuses} {
		probe := httptest.NewRequest(route.Method, "/", nil)
		browser = browser || refuses != nil && refuses(&server{}, probe, daemon, false) && !refuses(&server{}, probe, daemon, true)
	}
	return fencewrite.Route{
		Method: route.Method, RaisesFence: route.Caller.raisesFence(), Browser: browser, OAuthScopes: route.Caller.scopes(),
		ControllerRule: route.Caller.alternative() == controllerRule, WriteClass: string(route.Scope),
	}
}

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
// its handler replaced by one that fails the test for any row but a raise, and sends it the FENCEA
// daemon's write at Legion-Epoch FENCEA/1 while FENCEA's fence stands at 2, with an
// Idempotency-Key, on the daemon's own broker token (fenceDaemonToken). Each answers 409
// STALE_EPOCH, runs no handler and stores no request_keys row, but:
//
//   - the two raise rows (fenceRaiseRoutes), sent a raise to 3 and no key, whose handler runs:
//     the comparison passes over them, and their caller check admits the project's daemon;
//   - the rows no daemon credential passes (fenceOuterRefusal, by the test fencewrite puts to each
//     route), each answering its outer layer's own code; the walk must meet each of the three codes
//     at least once, or the derivation reads no row it was written for.
//
// It also holds each write route the walk built to the fence's wrapper as routeHandler mounts it
// (server.fenceMounted, unmountedWrites), the rows an outer layer refuses a daemon first among
// them, whose answer alone cannot show the wrapper. The routes the Legion daemon's client calls
// are held to fencewrite's walk by TestEachWriteOfTheDaemonsClientIsOnAWalkedRoute.
func TestEveryWriteRouteIsBehindTheFence(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{testHooks: true})
	caller := newBrokerCaller(t)
	const daemonToken = "the-fence-walk-daemon-token"
	rig.broker.Says(daemonToken, fenceDaemonToken(caller.jkt, fenceTestProject))
	fixture := seedCheckResult(t, rig, seedProject(t, rig, fenceTestProject, "Fence A"))
	if _, err := legion.RaiseFence(t.Context(), rig.database.Pool, fenceTestProject, 2, fenceTestDaemon, legion.RaiseHooks{}); err != nil {
		t.Fatalf("raise %s's fence to 2: %v", fenceTestProject, err)
	}

	routes := rig.served.routes()
	mounted := map[string]bool{}
	rig.served.fenceMounted = func(name string) { mounted[name] = true }
	keys := map[string]string{}
	raises, writes, refusedOutside, fenced := 0, 0, 0, 0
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
				t.Errorf("%s answered %d %s, want its outer layer's %s (fenceOuterRefusal: its row's class %q, caller rule %s)",
					name, response.Code, response.Body.String(), outer, route.Scope, route.Caller.Kind)
			}
		default:
			if response.Code != http.StatusConflict || refusal.Code != contracts.StaleEpochCode {
				t.Errorf("%s answered %d %s, want 409 %s before its handler", name, response.Code, response.Body.String(), contracts.StaleEpochCode)
				continue
			}
			fenced++
		}
	}
	if raises != len(fenceRaiseRoutes) {
		t.Errorf("the walk met %d of the raise rows %v, want both mounted", raises, fenceRaiseRoutes)
	}
	for _, code := range []string{apicode.BrowserSignInRequired.Name(), apicode.OAuthScopeRequired.Name(), apicode.ProjectScopeDeployment.Name()} {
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

	t.Logf("walked %d write routes: %d fenced, %d refused outside the wrapper %v, %d raise rows",
		writes, fenced, refusedOutside, outside, raises)
	if missing := unmountedWrites(routes, mounted); len(missing) > 0 {
		t.Errorf("routeHandler mounts the fence's wrapper on no chain of %v, want every write route's", missing)
	}
}

func unmountedWrites(routes []apiRoute, mounted map[string]bool) []string {
	var missing []string
	for _, route := range routes {
		if name := route.Method + " " + route.Pattern; route.Method != http.MethodGet && !mounted[name] {
			missing = append(missing, name)
		}
	}
	return missing
}

const (
	daemonClientWriteRouteCount = 20
	daemonClientWriteCallCount  = 26
)

var daemonClientWritesBeforeTheirRoute = map[string]bool{
	"POST /api/v2/comments/{}/direct-replies": true,
}

type daemonClientWrite struct {
	daemonclient.Call
	route *apiRoute
}

func daemonClientWrites(t *testing.T, routes []apiRoute) []daemonClientWrite {
	t.Helper()
	clientCalls, problems, err := daemonclient.Read(testcheckout.RepositoryRoot(t))
	if err != nil {
		t.Fatalf("read the daemon's client: %v", err)
	}
	for _, problem := range problems {
		t.Errorf("the daemon's client: %s", problem)
	}
	mounted := map[string][]int{}
	mux := http.NewServeMux()
	for index, route := range routes {
		shape := daemonclient.Shape(route.Method, route.Pattern)
		mounted[shape] = append(mounted[shape], index)
		mux.Handle(route.Method+" "+route.Pattern, http.NotFoundHandler())
	}
	writes := make([]daemonClientWrite, 0, len(clientCalls))
	called := map[string]bool{}
	for _, call := range clientCalls {
		shape := call.Method + " " + call.Pattern
		serving := mounted[shape]
		called[shape] = true
		switch {
		case daemonClientWritesBeforeTheirRoute[shape]:
			sample := httptest.NewRequest(call.Method, strings.ReplaceAll(call.Pattern, "{}", "sample"), nil)
			if _, served := mux.Handler(sample); served != "" {
				t.Errorf("%s:%d: the client's %s %s is in daemonClientWritesBeforeTheirRoute, the writes whose route the server does not mount, but the server's %s serves it now: take it out of that list, so this census holds it to fencewrite's walk",
					call.File, call.Line, call.Method, call.Pattern, served)
			}
			continue
		case len(serving) != 1:
			names := make([]string, len(serving))
			for at, index := range serving {
				names[at] = routes[index].Method + " " + routes[index].Pattern
			}
			t.Errorf("%s:%d: the client's %s %s is served by the mounted routes %v, want one", call.File, call.Line, call.Method, call.Pattern, names)
			continue
		}
		writes = append(writes, daemonClientWrite{Call: call, route: &routes[serving[0]]})
	}
	for _, shape := range slices.Sorted(maps.Keys(daemonClientWritesBeforeTheirRoute)) {
		if !called[shape] {
			t.Errorf("daemonClientWritesBeforeTheirRoute lists %s, which no write call of the daemon's client names: take it out of that list", shape)
		}
	}
	return writes
}

type daemonClientWriteRoute struct {
	Name  string
	Calls int
}

func daemonClientWriteRoutes(t *testing.T, routes []apiRoute) []daemonClientWriteRoute {
	t.Helper()
	writes := daemonClientWrites(t, routes)
	calls := map[string]int{}
	for _, write := range writes {
		calls[write.route.Method+" "+write.route.Pattern]++
	}
	written := make([]daemonClientWriteRoute, 0, len(calls))
	for _, name := range slices.Sorted(maps.Keys(calls)) {
		written = append(written, daemonClientWriteRoute{Name: name, Calls: calls[name]})
	}
	if len(written) != daemonClientWriteRouteCount || len(writes) != daemonClientWriteCallCount {
		t.Errorf("the daemon's client writes through %d routes at %d operation call sites of its transports, want %d at %d: %v",
			len(written), len(writes), daemonClientWriteRouteCount, daemonClientWriteCallCount, written)
	}
	return written
}

// TestEachWriteOfTheDaemonsClientIsOnAWalkedRoute holds each write call of the Legion daemon's
// client (daemonClientWrites) to a route the code rule fencewrite walks, so the rule has judged
// what each write the daemon sends runs. The rule cannot hold the client itself: the client is the
// source of another module, which no compile of package api's module takes as input.
// The route a deployment mounts that serves each call is one the walk takes
// (fencewrite.DaemonWrite), read off the route's row as the rule reads it off the route's
// declaration (fenceRoute): no GET, not the raise, and no route an outer layer refuses a daemon's
// credential on first. Each call that fails is named by its file, its line and its route, and each
// send of the client the reader cannot read by its file and line. A call that no route of the
// table serves is answered by the router itself, before any route's layers, and so has no effect
// to fence: such a call stands in daemonClientWritesBeforeTheirRoute, and fails once any route
// serves it as the server's http.ServeMux matches it, or once no write call names it.
func TestEachWriteOfTheDaemonsClientIsOnAWalkedRoute(t *testing.T) {
	t.Parallel()
	writes := daemonClientWrites(t, (&server{}).routes())
	if len(writes) == 0 {
		t.Fatalf("the reader reads no write call of the daemon's client under %s", daemonclient.Dir)
	}
	for _, write := range writes {
		name := write.route.Method + " " + write.route.Pattern
		if row := fenceRoute(*write.route); !fencewrite.DaemonWrite(row) {
			t.Errorf("%s:%d: the Legion daemon's client writes through %s, which the code rule fencewrite does not walk (fencewrite.DaemonWrite: raise %t, refused first by %q): "+
				"a write route the daemon calls must be one its credential reaches the fence's wrapper on", write.File, write.Line, name, row.RaisesFence, fencewrite.OuterRefusal(row))
		}
	}
}

// A raise of the fence of a project Dispatch does not hold never reaches the raise's handler: the
// daemon of that key answers 403 PROJECT_SCOPE, as the read of its scope's project finds no row,
// and a person whom sight lets through (viewerSeesEveryRow) 403 FENCE_WRITER.
func TestARaiseOfAMissingProjectsFenceNeverReachesItsHandler(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	const missing = "NOPE"
	route := tour.requireMounted(t, http.MethodPut, "/projects/{key}/legion/fence")
	person := tourRequest{Path: map[string]string{"key": missing}, Body: map[string]any{"epoch": 1}, As: tourPerson("alice")}
	for _, raise := range []struct {
		caller  string
		request tourRequest
		code    apicode.Code
	}{
		{"the daemon of " + missing, tour.legionFenceRaise(t, missing, 1), apicode.ProjectScope},
		{"a person", person, apicode.FenceWriter},
	} {
		response := tour.send(t, route, raise.request, "")
		if code, _ := refusalOf(t, response); response.Code != http.StatusForbidden || code != raise.code.Name() {
			t.Errorf("%s raising the fence of %s, a project Dispatch does not hold: answered %d %s, want 403 %s",
				raise.caller, missing, response.Code, response.Body.String(), raise.code.Name())
		}
	}
}
