package projectaccesstest

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// NewSilent takes every request and answers none until t ends, and answers its base URL: a
// Dispatch that hangs, for a test that a read made under a bounded route ends at its own limit
// (projectaccess.ReadContext) rather than at the client's ten seconds. Each request it holds is
// let go, answered 503, when t ends and before the server closes, so the test's cleanup waits on
// no call the client still holds open.
func NewSilent(t testing.TB) string {
	t.Helper()
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })
	return server.URL
}
