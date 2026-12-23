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

type dispatchFront struct {
	url  string
	stop chan struct{}

	mu   sync.Mutex
	held map[string]bool
	seen []frontArrival
}

type frontArrival struct {
	Path    string
	Arrived time.Time
	Ended   time.Time
}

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
		panic(http.ErrAbortHandler)
	}))
	f.url = server.URL
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(f.stop) })
	return f
}

// URL is the front's base URL, which a daemon's dispatch_url names.
func (f *dispatchFront) URL() string { return f.url }

func (f *dispatchFront) hold(path string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.held[path] = true
}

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

func (f *dispatchFront) arrive(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen = append(f.seen, frontArrival{Path: path, Arrived: time.Now()})
	return len(f.seen) - 1
}

func (f *dispatchFront) end(at int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen[at].Ended = time.Now()
}
