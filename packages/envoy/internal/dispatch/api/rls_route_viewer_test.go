package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestEveryRouteResolvesItsViewer: each row of the route table runs its statements as dispatch_app
// under its own caller's viewer, which the request resolves once. The first walk serves each row's
// own handler and allows it one resolution at most, since a row that sends no statement needs
// none. The second puts a stand-in in place of each handler, which reads twice, through the same
// chain, who the database takes the caller for.
func TestEveryRouteResolvesItsViewer(t *testing.T) {
	t.Parallel()
	const caller = "alice"
	recorder := &storetest.StatementRecorder{}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{tracer: recorder})
	resolutions := func(run func()) int {
		before := len(recorder.Statements())
		run()
		return len(slices.DeleteFunc(recorder.Statements()[before:], func(sql string) bool { return !isViewerResolve(sql) }))
	}

	routes := served.routes()
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		request := newDispatchRequest(t, route.Method, readOnlyProbePath(route.Pattern), nil, caller)
		if resolved := resolutions(func() { serveAnswer(t, handler, request) }); resolved > 1 {
			t.Errorf("%s resolved its caller's viewer %d times for one request, want once at most", name, resolved)
		}
	}

	ran := 0
	for index, route := range routes {
		name := route.Method + " " + route.Pattern
		var role, person string
		var failed error
		reached := false
		route.Handler = func(w http.ResponseWriter, r *http.Request) {
			reached = true
			for range 2 {
				if failed = served.deps.Store.Pool.QueryRow(r.Context(), `select current_user::text, coalesce(dispatch_viewer_person(), '')`).
					Scan(&role, &person); failed != nil {
					break
				}
			}
			w.WriteHeader(http.StatusNoContent)
		}
		chain := http.NewServeMux()
		chain.HandleFunc(name, served.routeHandler(route))
		var body any
		if route.Method != http.MethodGet {
			body = json.RawMessage(routeProbeBody(route))
		}
		request := newDispatchRequest(t, route.Method, readOnlyProbePath(route.Pattern), body, caller)
		request.Header.Set(contracts.IdempotencyKeyHeader, "route-viewer-"+strconv.Itoa(index))
		resolved := resolutions(func() { serveAnswer(t, chain, request) })
		switch {
		case !reached:
			continue
		case failed != nil:
			t.Errorf("%s: a statement of its handler failed: %v", name, failed)
		case role != store.RequestRole || person != model.CanonicalLogin(caller):
			t.Errorf("%s ran its handler's statements as %q for %q, want %s for its caller %q", name, role, person, store.RequestRole, caller)
		case resolved != 1:
			t.Errorf("%s resolved its caller's viewer %d times for one request, want once", name, resolved)
		}
		ran++
	}
	if ran < len(routes)/3 {
		t.Errorf("%d of %d rows ran their handler, so the walk proves too few: a layer refuses the probes of the others", ran, len(routes))
	}
}
