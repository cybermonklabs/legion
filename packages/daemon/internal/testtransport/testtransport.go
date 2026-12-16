// Package testtransport keeps the requests a test binary sends on http.DefaultTransport out of
// reach of every other test server's Close
// (docs/testing/a-request-on-httpdefaulttransport-beside-other-tests-servers.md).
package testtransport

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// Shared is http.DefaultTransport in a test binary whose TestMain calls Install: the default
// transport under a type whose one method is RoundTrip. httptest.Server.Close closes the idle
// connections of http.DefaultTransport only when it has a CloseIdleConnections method
// (net/http/httptest's Server.Close), so no test server's Close reaches a request on the default
// transport (RequireCloseLeavesConnectionOpen). It is no *http.Transport: code that reads
// http.DefaultTransport as one after Install panics. internal/workspace's bucketClient and
// k8s.io/apimachinery's util/net read it so in a package variable's initializer, which Go runs
// before TestMain. cloud.google.com/go/auth reads it so when it loads a GDCH or an X.509 workload
// credential, which no test here does.
type Shared struct{ http.RoundTripper }

// Install puts http.DefaultTransport under Shared. A TestMain calls it before m.Run.
func Install() { http.DefaultTransport = Shared{http.DefaultTransport} }

// RequireCloseLeavesConnectionOpen fails t unless a request on http.DefaultTransport keeps its
// connection when another server of this process closes. httptest.Server.Close also closes the
// idle connections of http.DefaultTransport, and a request that is about to reuse one of them then
// fails with "http: CloseIdleConnections called". That instant is too short for a test to meet at
// will, so this holds what the failure needs: after another server's Close, the next request goes
// out on the connection the first one left open, not on a new one. Each answer is a 204, which has
// no body, so the connection is idle again before the request returns. Install is what keeps the
// connection open.
func RequireCloseLeavesConnectionOpen(t testing.TB) {
	t.Helper()
	var mu sync.Mutex
	var from []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		from = append(from, r.RemoteAddr)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	get := func() {
		t.Helper()
		response, err := http.DefaultClient.Get(server.URL)
		if err != nil {
			t.Fatalf("GET %s: %v", server.URL, err)
		}
		_ = response.Body.Close()
	}

	get()
	// Another test's server, as that test ends.
	httptest.NewServer(http.NotFoundHandler()).Close()
	get()

	mu.Lock()
	defer mu.Unlock()
	if len(from) != 2 || from[0] != from[1] {
		t.Fatalf("the two requests came from %v, want both from one connection: another server's Close closed the connection", from)
	}
}
