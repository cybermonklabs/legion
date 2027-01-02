//go:build testhooks

package apitest

import (
	"net/http"
	"testing"
)

// RouteRegistrar registers handlers, as http.ServeMux does.
type RouteRegistrar interface {
	Handle(pattern string, handler http.Handler)
	HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request))
}

// UnansweredRequests registers each route on the test's mux and on a twin of it. The mux then sends
// each request that no route matches to the twin, which answers it as the mux alone would.
type UnansweredRequests struct {
	Mux  RouteRegistrar
	twin *http.ServeMux
}

// NewUnansweredRequests is a registrar for mux.
func NewUnansweredRequests(mux RouteRegistrar) *UnansweredRequests {
	return &UnansweredRequests{Mux: mux, twin: http.NewServeMux()}
}

// Handle registers handler on both muxes.
func (u *UnansweredRequests) Handle(pattern string, handler http.Handler) {
	u.Mux.Handle(pattern, handler)
	u.twin.Handle(pattern, handler)
}

// HandleFunc registers handler on both muxes.
func (u *UnansweredRequests) HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	u.Handle(pattern, http.HandlerFunc(handler))
}

// Log writes a line to the log of t for each request that no route answers.
func (u *UnansweredRequests) Log(t testing.TB, mux *http.ServeMux) {
	t.Helper()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if _, pattern := u.twin.Handler(r); pattern == "" {
			t.Logf("unmatched request: %s %s %s", t.Name(), r.Method, r.URL.EscapedPath())
		}
		u.twin.ServeHTTP(w, r)
	})
}
