//go:build e2e

package daemon

import (
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"sync"
	"testing"
	"time"
)

// dispatchFront is a reverse proxy a live proof puts between the daemon and a scratch Dispatch, so
// that chosen routes of that Dispatch time out: the daemon's dispatch_url names the front. A GET of
// a held path is never forwarded and never answered, so it ends only when its caller gives up, as a
// read of a route that does not answer ends at its client's timeout; the front keeps when each such
// request arrived and when it ended. Every other request reaches Dispatch unchanged. Unlike
// reasonGate, which releases each request it stops, the front releases none. A driver's own calls
// go to Dispatch directly and never pass through it.
type dispatchFront struct {
	url string
	// stop ends each held request when the test ends: the server's Close waits for every request
	// in flight, and the daemon that made one may never give it up. Such a request keeps its zero
	// Ended, since its caller did not give it up.
	stop chan struct{}

	mu   sync.Mutex
	held map[string]bool
	seen []frontArrival
}

// frontArrival is one held request: its path, when it reached the front, and when its caller gave
// it up, zero while it is held.
type frontArrival struct {
	Path    string
	Arrived time.Time
	Ended   time.Time
}

// newDispatchFront starts a front that forwards to upstream, a scratch Dispatch's base URL, and
// holds nothing until hold names a path.
func newDispatchFront(t *testing.T, upstream string) *dispatchFront {
	t.Helper()
	target, err := url.Parse(upstream)
	if err != nil {
		t.Fatalf("parse the Dispatch the front forwards to, %q: %v", upstream, err)
	}
	f := &dispatchFront{stop: make(chan struct{}), held: map[string]bool{}}
	proxy := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(target) }}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !f.holds(r.URL.Path) {
			proxy.ServeHTTP(w, r)
			return
		}
		at := f.arrive(r.URL.Path)
		select {
		case <-r.Context().Done():
			f.end(at)
		case <-f.stop:
		}
		// The connection closes with no answer on it, whichever ended the request: an answer
		// written to a caller that gave up would reach nobody, and one written at the test's end
		// would be an answer the route never gives.
		panic(http.ErrAbortHandler)
	}))
	f.url = server.URL
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(f.stop) })
	return f
}

// URL is the front's base URL, which a daemon's dispatch_url names.
func (f *dispatchFront) URL() string { return f.url }

// hold makes each GET of path that reaches the front from now on a held request.
func (f *dispatchFront) hold(path string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.held[path] = true
}

// arrivals is each held request of path, in the order they reached the front.
func (f *dispatchFront) arrivals(path string) []frontArrival {
	f.mu.Lock()
	defer f.mu.Unlock()
	var of []frontArrival
	for _, arrival := range f.seen {
		if arrival.Path == path {
			of = append(of, arrival)
		}
	}
	return of
}

func (f *dispatchFront) holds(path string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.held[path]
}

// arrive keeps a held request of path that reached the front now, and answers its place.
func (f *dispatchFront) arrive(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen = append(f.seen, frontArrival{Path: path, Arrived: time.Now()})
	return len(f.seen) - 1
}

// end keeps that the caller of the held request at place at gave it up now.
func (f *dispatchFront) end(at int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen[at].Ended = time.Now()
}
