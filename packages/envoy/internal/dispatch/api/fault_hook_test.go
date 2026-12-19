package api

import (
	"net/http"
	"testing"
)

// faultHookPaths are the two paths the fault test hook answers a point at: its /api/v1 path and
// its /api/v2/_test path (testHookV2Pattern).
var faultHookPaths = []string{"/api/v1/_test/faults/", "/api/v2/_test/faults/"}

// The search-results point fails the results read of GET /api/v1/search/results, which the route
// answers as it answers every failure of that read no refusal names: 500 INTERNAL "internal server
// error". Clearing the point answers the same search 200 again. The hook answers at both its
// paths, and each acts on the one point.
func TestTheSearchResultsFaultAnswersTheSearchRoutesOwnFailure(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{testHooks: true})
	const search = "/api/v1/search/results?q=quill"
	if response := dispatchRequest(t, handler, http.MethodGet, search, nil, "alice"); response.Code != http.StatusOK {
		t.Fatalf("the search before any fault: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	for _, hook := range faultHookPaths {
		if set := dispatchRequest(t, handler, http.MethodPut, hook+"search-results", nil, "alice"); set.Code != http.StatusNoContent {
			t.Fatalf("PUT %ssearch-results: status=%d body=%s, want 204", hook, set.Code, set.Body.String())
		}
		failed := dispatchRequest(t, handler, http.MethodGet, search, nil, "alice")
		if code, text := refusalOf(t, failed); failed.Code != http.StatusInternalServerError || code != "INTERNAL" || text != "internal server error" {
			t.Fatalf("the search with search-results set by %s: status=%d body=%s, want 500 INTERNAL %q",
				hook, failed.Code, failed.Body.String(), "internal server error")
		}
		if cleared := dispatchRequest(t, handler, http.MethodDelete, hook+"search-results", nil, "alice"); cleared.Code != http.StatusNoContent {
			t.Fatalf("DELETE %ssearch-results: status=%d body=%s, want 204", hook, cleared.Code, cleared.Body.String())
		}
		if response := dispatchRequest(t, handler, http.MethodGet, search, nil, "alice"); response.Code != http.StatusOK {
			t.Fatalf("the search once %s cleared search-results: status=%d body=%s, want 200", hook, response.Code, response.Body.String())
		}
	}
}

// A point the hook does not know is refused 400 FAULT_POINT_INPUT, naming the points it knows, at
// both paths and for both methods; a DELETE of a point that is not set, or a PUT of one already
// set, is no mistake and answers 204.
func TestTheFaultHookRefusesAPointItDoesNotKnow(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{testHooks: true})
	for _, hook := range faultHookPaths {
		for _, method := range []string{http.MethodPut, http.MethodDelete} {
			refused := dispatchRequest(t, handler, method, hook+"no-such-point", nil, "alice")
			if refused.Code != http.StatusBadRequest {
				t.Fatalf("%s %sno-such-point: status=%d body=%s, want 400", method, hook, refused.Code, refused.Body.String())
			}
			if code, text := refusalOf(t, refused); code != "FAULT_POINT_INPUT" || text != "point must be one of event-head, search-results" {
				t.Fatalf("%s %sno-such-point: body=%s, want FAULT_POINT_INPUT naming the points", method, hook, refused.Body.String())
			}
		}
	}
	for _, step := range []string{http.MethodDelete, http.MethodPut, http.MethodPut, http.MethodDelete, http.MethodDelete} {
		if response := dispatchRequest(t, handler, step, "/api/v1/_test/faults/event-head", nil, "alice"); response.Code != http.StatusNoContent {
			t.Fatalf("%s /api/v1/_test/faults/event-head: status=%d body=%s, want 204", step, response.Code, response.Body.String())
		}
	}
}

// Without test hooks the fault hook is not mounted: each of its routes answers 404, as every other
// test hook's does, and the search it would fail answers 200.
func TestTheFaultHookIsMountedOnlyUnderTestHooks(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	for _, hook := range faultHookPaths {
		for _, method := range []string{http.MethodPut, http.MethodDelete} {
			if response := dispatchRequest(t, handler, method, hook+"search-results", nil, "alice"); response.Code != http.StatusNotFound {
				t.Fatalf("%s %ssearch-results without test hooks: status=%d body=%s, want 404", method, hook, response.Code, response.Body.String())
			}
		}
	}
	if response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/search/results?q=quill", nil, "alice"); response.Code != http.StatusOK {
		t.Fatalf("the search without test hooks: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
}
