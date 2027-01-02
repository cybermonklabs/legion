package apitest

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/listenertest"
	"github.com/sjawhar/envoy/listenerwire"
)

// StartListener runs the real listener on the NATS server at natsURL until t ends, with its endpoints for
// Dispatch and the shared agent token token, and returns its address once it is ready.
func StartListener(t testing.TB, natsURL, token string) string {
	t.Helper()
	listener := listenertest.Start(t, listenertest.Options{
		NATSURL: natsURL, MachineID: "removal", Token: token, Env: []string{"ENVOY_DISPATCH_ENDPOINTS=on"},
	})
	listener.WaitForOutput(t, `"msg":"envoy-listener ready (NATS connected)"`)
	return listener.URL
}

// SessionsFront passes each question of a server on to the real listener, but for a change of the record of a
// session that the test refuses or holds. URL is its address for a built Dispatch with
// DISPATCH_TEST_SESSIONS_AT_ENVOY_URL, and answers a change of a session's follows alone.
type SessionsFront struct {
	envoy.SessionsClient
	URL string

	mu      sync.Mutex
	refused map[string]bool
	held    map[string]chan struct{}
}

// NewSessionsFront is a front of sessions until t ends.
func NewSessionsFront(t testing.TB, sessions envoy.SessionsClient) *SessionsFront {
	t.Helper()
	front := &SessionsFront{SessionsClient: sessions, refused: map[string]bool{}, held: map[string]chan struct{}{}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var change struct {
			SessionID string   `json:"session_id"`
			Topics    []string `json:"topics"`
		}
		err := errors.New("the front answers no such question")
		if r.URL.Path == "/__envoy/unfollow" {
			err = json.NewDecoder(r.Body).Decode(&change)
		}
		var removed []string
		if err == nil {
			removed, err = front.Unfollow(r.Context(), change.SessionID, change.Topics, listenerwire.UnfollowAsker{Kind: listenerwire.UnfollowAskerPerson})
		}
		if err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error(), "reason": listenerwire.DispatchUnavailableFailed})
			return
		}
		_ = json.NewEncoder(w).Encode(removed)
	}))
	testcleanup.Add(t, server.Close)
	front.URL = server.URL
	return front
}

// Refuse answers each change of session's record with an error, and the listener gets none.
func (f *SessionsFront) Refuse(session string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refused[session] = true
}

// Hold keeps the next change of session's record from the listener until its caller is gone, and
// returns a channel that tells when it arrived.
func (f *SessionsFront) Hold(session string) <-chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	held := make(chan struct{}, 1)
	f.held[session] = held
	return held
}

func (f *SessionsFront) Unfollow(ctx context.Context, session string, topics []string, asker listenerwire.UnfollowAsker) ([]string, error) {
	f.mu.Lock()
	refused, held := f.refused[session], f.held[session]
	f.mu.Unlock()
	switch {
	case refused:
		return nil, &envoybus.ErrUnavailable{Reason: listenerwire.DispatchUnavailableFailed, Err: errors.New("the test refuses the change")}
	case held != nil:
		held <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return f.SessionsClient.Unfollow(ctx, session, topics, asker)
}
