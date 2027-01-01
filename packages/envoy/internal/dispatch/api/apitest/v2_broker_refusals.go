//go:build testhooks

package apitest

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

type refusingBroker struct {
	Server     *httptest.Server
	mu         sync.Mutex
	status     int
	body       string
	retryAfter string
	called     []string
}

func NewRefusingBroker(t *testing.T) *refusingBroker {
	t.Helper()
	broker := &refusingBroker{}
	broker.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		broker.mu.Lock()
		broker.called = append(broker.called, r.Method+" "+r.URL.Path)
		status, body, retryAfter := broker.status, broker.body, broker.retryAfter
		broker.mu.Unlock()
		if retryAfter != "" {
			w.Header().Set("Retry-After", retryAfter)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	testcleanup.Add(t, broker.Server.Close)
	return broker
}

func (b *refusingBroker) Refuse(status int, body, retryAfter string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.status, b.body, b.retryAfter, b.called = status, body, retryAfter, nil
}

func (b *refusingBroker) Calls() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.called)
}
