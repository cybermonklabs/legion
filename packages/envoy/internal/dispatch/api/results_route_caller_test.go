package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/githubrate"
)

func TestTheResultsRoutesAreTaggedResultsForTheWholeHandler(t *testing.T) {
	t.Parallel()
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	key := createTestIssue(t, handler, "RTAG", "Results route caller tags")
	mux := http.NewServeMux()
	var caller string
	for _, route := range served.routes() {
		route.Handler = func(w http.ResponseWriter, r *http.Request) {
			caller = githubrate.CallerOf(r.Context())
			w.WriteHeader(http.StatusNoContent)
		}
		mux.HandleFunc(route.Method+" "+route.Pattern, served.routeHandler(route))
	}
	for _, row := range []struct{ path, want string }{
		{"/api/v1/issues/" + key + "/results", "results"},
		{"/api/v2/issues/" + key + "/checks", "results"},
		{"/api/v1/issues/" + key, "api"},
	} {
		caller = ""
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, newDispatchRequest(t, http.MethodGet, row.path, nil, "alice"))
		if response.Code != http.StatusNoContent || caller != row.want {
			t.Errorf("GET %s: status %d, handler started with caller %q; want 204 and %q: %s", row.path, response.Code, caller, row.want, response.Body.String())
		}
	}
}
