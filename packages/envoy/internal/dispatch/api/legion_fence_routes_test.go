package api

//ci:reads packages/daemon/internal/dispatch/**/*.go daemonClientWriteRoutes (TestARaiseRefusesEachDaemonRouteBeforeItCommits) reads the Legion daemon's client, runtime-relative to the repository root (repositoryRoot), for each write route it calls

// legion_fence_routes_test.go holds the Legion fence's first check over its class: every write
// route both versions mount runs behind the wrapper (fenceDaemonWrites). It also lists the write
// routes the Legion daemon's client calls (daemonClientWriteRoutes), for the test that sends a
// write to each; the code rule fencewrite holds each of them to its walk.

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
	"github.com/sjawhar/envoy/internal/lint/fencewrite"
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
// OAUTH_SCOPE_REQUIRED, but a row that names the controller rule (routeRow.OAuthAlternative): the
// scope gate lets a credential that proves its session past it, as the daemon's does, and the
// rule's own gate (gateControllerRule) runs inside the wrapper. Of the rest, a write that belongs
// to the deployment (scopeDeployment) is the project check's PROJECT_SCOPE_DEPLOYMENT: a daemon's
// token names its one project.
func fenceOuterRefusal(route apiRoute) string {
	switch {
	case route.OAuthAlternative != controllerRule &&
		slices.ContainsFunc(route.OAuthScopes, func(s string) bool { return s != model.ScopeLegionStatus }):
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
// It also holds each write route the walk built to the fence's wrapper as routeHandler mounts it
// (server.fenceMounted, unmountedWrites), the rows an outer layer refuses a daemon first among
// them, whose answer alone cannot show the wrapper. The routes the Legion daemon's client calls
// are the fencewrite analyzer's to hold (internal/lint/fencewrite).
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
			fenced++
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

	t.Logf("walked %d write routes: %d fenced, %d refused outside the wrapper %v, %d raise rows",
		writes, fenced, refusedOutside, outside, raises)
	if missing := unmountedWrites(routes, mounted); len(missing) > 0 {
		t.Errorf("routeHandler mounts the fence's wrapper on no chain of %v, want every write route's", missing)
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

// The count of what the Legion daemon's client (fencewrite.ClientDir) writes through today, which
// daemonClientWriteRoutes holds the client to, so a write route added to the client, or taken out
// of it, is seen here.
const (
	daemonClientWriteRouteCount = 21
	daemonClientWriteCallCount  = 26
)

// daemonClientWriteRoute is one write route the Legion daemon's client calls: the mounted route
// that serves it, "<method> <pattern>", and how many concrete calls of the client's transport
// methods (fencewrite.ReadClient) name it.
type daemonClientWriteRoute struct {
	Name  string
	Calls int
}

// daemonClientWriteRoutes is every write route the Legion daemon's client calls, read from the
// client's source by the reader the code rule fencewrite holds those routes to its walk with
// (fencewrite.ReadClient) rather than written out here: each is the route of routes whose pattern
// a call's fits (fencewrite.Shape), sorted by name. It fails t on a call the reader cannot read, on
// a call no mounted route serves or two serve, and on a count of routes or of calls other than
// daemonClientWriteRouteCount and daemonClientWriteCallCount.
func daemonClientWriteRoutes(t *testing.T, routes []apiRoute) []daemonClientWriteRoute {
	t.Helper()
	clientCalls, problems, err := fencewrite.ReadClient(repositoryRoot(t))
	if err != nil {
		t.Fatalf("read the daemon's client: %v", err)
	}
	for _, problem := range problems {
		t.Errorf("the daemon's client: %s", problem)
	}
	mounted := map[string][]string{}
	for _, route := range routes {
		shape := fencewrite.Shape(route.Method, route.Pattern)
		mounted[shape] = append(mounted[shape], route.Method+" "+route.Pattern)
	}
	calls := map[string]int{}
	total := 0
	for _, call := range clientCalls {
		names := mounted[call.Method+" "+call.Pattern]
		if len(names) != 1 {
			t.Errorf("%s:%d: the client's %s %s is served by the mounted routes %v, want one", call.File, call.Line, call.Method, call.Pattern, names)
			continue
		}
		calls[names[0]]++
		total++
	}
	written := make([]daemonClientWriteRoute, 0, len(calls))
	for _, name := range slices.Sorted(maps.Keys(calls)) {
		written = append(written, daemonClientWriteRoute{Name: name, Calls: calls[name]})
	}
	if len(written) != daemonClientWriteRouteCount || total != daemonClientWriteCallCount {
		t.Errorf("the daemon's client writes through %d routes at %d operation call sites of its transports, want %d at %d: %v",
			len(written), total, daemonClientWriteRouteCount, daemonClientWriteCallCount, written)
	}
	return written
}
