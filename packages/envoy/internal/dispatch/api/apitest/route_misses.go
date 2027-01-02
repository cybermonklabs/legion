//go:build testhooks

package apitest

import (
	"net/http"
	"testing"
)

// ObserveRouteMisses records requests that no registered method and path answer.
func ObserveRouteMisses(t testing.TB, mux *http.ServeMux, handler http.Handler) http.Handler {
	t.Helper()
	return observeRouteMisses(mux, handler, func(method, path string) {
		t.Logf("unmatched request: %s %s %s", t.Name(), method, path)
	})
}

func observeRouteMisses(mux *http.ServeMux, handler http.Handler, record func(string, string)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, pattern := mux.Handler(r); pattern == "" {
			record(r.Method, r.URL.EscapedPath())
		}
		handler.ServeHTTP(w, r)
	})
}
