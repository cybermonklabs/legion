//go:build testhooks

package testserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

type CollaboratorsListener struct {
	Kind     apitest.CollaboratorsListenerKind
	mu       sync.Mutex
	requests int
}

func (l *CollaboratorsListener) Serve(t *testing.T) TestServerOptions {
	t.Helper()
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		l.requests++
		l.mu.Unlock()
		session, lookup := strings.CutPrefix(r.URL.Path, "/v1/registry/")
		switch {
		case l.Kind == apitest.ListenerHolding:
			select {
			case <-release:
			case <-r.Context().Done():
			}
		case lookup:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "no live session " + session})
		case l.Kind == apitest.ListenerFailing:
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "nats: no responders available for request"})
		default:
			t.Errorf("the listener was asked %s %s", r.Method, r.URL.String())
			http.NotFound(w, r)
		}
	}))
	testcleanup.Add(t, server.Close)
	testcleanup.Add(t, func() { close(release) })
	options := TestServerOptions{EnvoyURL: server.URL}
	if l.Kind == apitest.ListenerHolding {
		options.EnvoyTimeout = 100 * time.Millisecond
	}
	return options
}

func (l *CollaboratorsListener) RequestCount() int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.requests
}
