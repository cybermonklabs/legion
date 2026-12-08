package ciphertest

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// A browser NewBrowser makes with no transport of the caller's keeps its connection when another
// server of the test process closes. httptest.Server.Close also closes the idle connections of
// http.DefaultTransport (net/http/httptest's Server.Close), and a request about to reuse one of
// them then fails with "http: CloseIdleConnections called". That instant is too short for a test
// to meet at will, so this test holds what the failure needs: after another server's Close, the
// browser's next request goes out on the connection its first one left open, not on a new one.
// Each answer is a 204, which has no body, so the connection is idle again before the request
// returns. The browser's own transport is what keeps the connection open.
func TestAnotherServersCloseLeavesABrowsersConnectionOpen(t *testing.T) {
	var mu sync.Mutex
	var from []string
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		from = append(from, r.RemoteAddr)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer broker.Close()
	b := NewBrowser(t, broker.URL, nil, nil)
	get := func() {
		t.Helper()
		if res := b.Get(t, "/"); res.Status != http.StatusNoContent {
			t.Fatalf("GET %s/ = %d, want 204:\n%s", broker.URL, res.Status, res.Body)
		}
	}

	get()
	// Another test's server, as that test ends.
	httptest.NewServer(http.NotFoundHandler()).Close()
	get()

	mu.Lock()
	defer mu.Unlock()
	if len(from) != 2 || from[0] != from[1] {
		t.Fatalf("the browser's two requests came from %v, want both from one connection: another server's Close closed the browser's connection", from)
	}
}
