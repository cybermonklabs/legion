package apitest

import (
	"context"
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

// SessionsFront passes each question on to the real listener, but for a change of the record of a session that
// the test refuses.
type SessionsFront struct {
	envoy.SessionsClient
	refused sync.Map
}

// Refuse answers each change of session's record with an error, and the listener gets none.
func (f *SessionsFront) Refuse(session string) { f.refused.Store(session, true) }

func (f *SessionsFront) Unfollow(ctx context.Context, session string, topics []string, asker listenerwire.UnfollowAsker) ([]string, error) {
	if _, refused := f.refused.Load(session); refused {
		return nil, &envoybus.ErrUnavailable{Reason: listenerwire.DispatchUnavailableFailed, Err: errors.New("the test refuses the change")}
	}
	return f.SessionsClient.Unfollow(ctx, session, topics, asker)
}

// HoldUnfollow is an address for a Dispatch with DISPATCH_TEST_SESSIONS_AT_ENVOY_URL. It holds each change of a
// session's follows until its caller is gone, and tells on the channel that the first one arrived.
func HoldUnfollow(t testing.TB) (address string, arrived <-chan struct{}) {
	t.Helper()
	held := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/__envoy/unfollow" {
			http.Error(w, `{"error":"the test answers no such question","reason":"failed"}`, http.StatusServiceUnavailable)
			return
		}
		select {
		case held <- struct{}{}:
		default:
		}
		<-r.Context().Done()
	}))
	testcleanup.Add(t, server.Close)
	return server.URL, held
}
