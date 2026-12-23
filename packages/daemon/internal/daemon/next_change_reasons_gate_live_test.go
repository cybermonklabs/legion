//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"sync"
	"testing"
	"time"

	envoytestwait "github.com/sjawhar/envoy/testwait"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Unlike rankProxy's response hold, this gate stops the request before Dispatch computes it.
// Fixture reads use scratchDispatch.base directly and never pass through this gate.
type reasonExchange struct {
	Ordinal   int
	Query     string
	Arrived   time.Time
	Forwarded time.Time
	Status    int
	Body      []byte
	Error     string
	gated     bool
	release   chan struct{}
	done      chan struct{}
	once      sync.Once
}

func (x *reasonExchange) open() { x.once.Do(func() { close(x.release) }) }

type reasonGate struct {
	mu        sync.Mutex
	armed     bool
	admitted  int
	active    int
	ordinal   int
	pending   chan *reasonExchange
	cancel    context.CancelFunc
	ctx       context.Context
	url       string
	exchanges []*reasonExchange
}

func newReasonGate(t *testing.T, base, issue string) *reasonGate {
	t.Helper()
	upstream, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	g := &reasonGate{ctx: ctx, cancel: cancel, pending: make(chan *reasonExchange, 32)}
	route := "/api/v1/issues/" + issue + "/results"
	proxy := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(upstream)
		if r.In.Method == http.MethodGet && r.In.URL.Path == route {
			// Ask Dispatch for plain JSON, as plansKept does. Forwarding the daemon's gzip
			// header would leave the capture compressed: Go decodes only gzip it asked for.
			r.Out.Header.Set("Accept-Encoding", "identity")
		}
	}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != route {
			proxy.ServeHTTP(w, r)
			return
		}
		g.mu.Lock()
		g.ordinal++
		x := &reasonExchange{Ordinal: g.ordinal, Query: r.URL.RequestURI(), Arrived: time.Now().UTC(), release: make(chan struct{}), done: make(chan struct{})}
		g.exchanges = append(g.exchanges, x)
		armed := g.armed
		x.gated = armed
		if !armed {
			g.active++
		}
		g.mu.Unlock()
		defer close(x.done)
		if armed {
			select {
			case g.pending <- x:
			case <-g.ctx.Done():
				return
			case <-r.Context().Done():
				x.Error = r.Context().Err().Error()
				return
			}
			select {
			case <-x.release:
			case <-g.ctx.Done():
				return
			case <-r.Context().Done():
				x.Error = r.Context().Err().Error()
				return
			}
			g.mu.Lock()
			g.admitted++
			g.mu.Unlock()
		} else {
			defer func() { g.mu.Lock(); g.active--; g.mu.Unlock() }()
		}
		x.Forwarded = time.Now().UTC()
		// Record the real upstream response without changing its bytes, headers or status.
		capture := httptest.NewRecorder()
		proxy.ServeHTTP(capture, r)
		x.Status, x.Body = capture.Code, bytes.Clone(capture.Body.Bytes())
		if err := plainCoding(capture.Header()); err != nil {
			x.Error = err.Error()
		}
		for key, values := range capture.Header() {
			w.Header()[key] = values
		}
		w.WriteHeader(x.Status)
		_, _ = w.Write(x.Body)
	}))
	g.url = server.URL
	t.Cleanup(server.Close)
	t.Cleanup(cancel)
	return g
}

func (g *reasonGate) arm(t *testing.T) {
	t.Helper()
	g.mu.Lock()
	g.armed = true
	g.mu.Unlock()
	testwait.Eventually(t, "pre-gate results exchanges to finish", func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return g.active == 0
	})
}

func (g *reasonGate) next(t *testing.T) *reasonExchange {
	t.Helper()
	var x *reasonExchange
	if !envoytestwait.Holds(6*time.Second, 5*time.Millisecond, func() bool {
		select {
		case x = <-g.pending:
			return true
		default:
			return false
		}
	}) {
		t.Fatal("no daemon results GET reached the request gate")
	}
	select {
	case <-x.done:
		t.Fatalf("results request %d ended before release: %s", x.Ordinal, x.Error)
	default:
	}
	if time.Since(x.Arrived) > 8*time.Second {
		t.Fatalf("results request %d is too old to release inside the Dispatch client's 10-second timeout", x.Ordinal)
	}
	return x
}

func (g *reasonGate) count() int { g.mu.Lock(); defer g.mu.Unlock(); return g.admitted }

func (g *reasonGate) check(t *testing.T) {
	t.Helper()
	g.mu.Lock()
	exchanges := append([]*reasonExchange(nil), g.exchanges...)
	g.mu.Unlock()
	for _, x := range exchanges {
		if !x.gated {
			continue
		}
		select {
		case <-x.done:
			if x.Error != "" || x.Status != http.StatusOK {
				t.Fatalf("results request %d failed before teardown, not a baseline miss: HTTP %d %s", x.Ordinal, x.Status, x.Error)
			}
		default:
		}
	}
}

func (g *reasonGate) release(t *testing.T, x *reasonExchange) {
	t.Helper()
	x.open()
	if !envoytestwait.Holds(8*time.Second, 5*time.Millisecond, func() bool {
		select {
		case <-x.done:
			return true
		default:
			return false
		}
	}) {
		t.Fatalf("results exchange %d did not finish", x.Ordinal)
	}
	if x.Error != "" || x.Status != http.StatusOK {
		t.Fatalf("results exchange %d failed, not a baseline miss: HTTP %d %s %s", x.Ordinal, x.Status, x.Body, x.Error)
	}
}

// A canceled blocked handler is a failed read, never a behavioral miss. Cancel only at teardown.
func reasonRead(t *testing.T, client *http.Client, method, address, header, value string, body io.Reader) (int, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, address, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if header != "" {
		req.Header.Set(header, value)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, address, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(fmt.Errorf("read %s: %w", address, err))
	}
	return resp.StatusCode, data
}
