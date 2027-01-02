//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestRouteMissesDistinguishAnUnmatchedAddressFromAHandlers404(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /issues/{key}", http.NotFound)
	var misses []string
	handler := observeRouteMisses(mux, mux, func(method, path string) {
		misses = append(misses, method+" "+path)
	})
	for _, request := range []struct{ method, path string }{
		{http.MethodGet, "/issues/CORE-1"},
		{http.MethodHead, "/issues/CORE-1"},
		{http.MethodGet, "/isues/CORE-1"},
		{http.MethodPost, "/issues/CORE-1"},
	} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(request.method, request.path, nil))
		if response.Code != http.StatusNotFound && response.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s %s answered %d, want 404 or 405", request.method, request.path, response.Code)
		}
	}
	if want := []string{"GET /isues/CORE-1", "POST /issues/CORE-1"}; !slices.Equal(misses, want) {
		t.Errorf("unmatched requests = %q, want %q", misses, want)
	}
}
