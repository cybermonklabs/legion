package apitest

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/listenertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

// StartListener runs the real listener on the NATS server at natsURL until t ends, with the shared
// agent token token and the settings env, and returns its address once it is ready.
func StartListener(t testing.TB, natsURL, token string, env ...string) string {
	t.Helper()
	listener := listenertest.Start(t, listenertest.Options{NATSURL: natsURL, MachineID: "removal", Token: token, Env: env})
	listener.WaitForOutput(t, `"msg":"envoy-listener ready (NATS connected)"`)
	return listener.URL
}

// ListenerFront stands before the real listener at URL and passes every request on, but for a change
// of the record of a session that the test refuses or holds.
type ListenerFront struct {
	URL string

	mu      sync.Mutex
	refused map[string]bool
	held    map[string]chan struct{}
}

// NewListenerFront is a front of the listener at the address listener, until t ends.
func NewListenerFront(t testing.TB, listener string) *ListenerFront {
	t.Helper()
	target, err := url.Parse(listener)
	if err != nil {
		t.Fatalf("parse the listener's address %q: %v", listener, err)
	}
	forward := httputil.NewSingleHostReverseProxy(target)
	forward.Transport = unsubscribeClient.Transport
	front := &ListenerFront{refused: map[string]bool{}, held: map[string]chan struct{}{}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/interests/unsubscribe" {
			forward.ServeHTTP(w, r)
			return
		}
		body, err := io.ReadAll(r.Body)
		var change listenerwire.UnsubscribeRequest
		if err == nil {
			err = json.Unmarshal(body, &change)
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		front.mu.Lock()
		refused, held := front.refused[change.SessionID], front.held[change.SessionID]
		front.mu.Unlock()
		switch {
		case refused:
			http.Error(w, "the test refuses the change", http.StatusServiceUnavailable)
		case held != nil:
			held <- struct{}{}
			<-r.Context().Done()
		default:
			r.Body = io.NopCloser(bytes.NewReader(body))
			forward.ServeHTTP(w, r)
		}
	}))
	testcleanup.Add(t, server.Close)
	front.URL = server.URL
	return front
}

// Refuse answers each change of session's record with an error, and the listener gets none.
func (f *ListenerFront) Refuse(session string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refused[session] = true
}

// Hold keeps the next change of session's record from the listener until its caller is gone, and
// returns a channel that tells when it arrived.
func (f *ListenerFront) Hold(session string) <-chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	held := make(chan struct{}, 1)
	f.held[session] = held
	return held
}
