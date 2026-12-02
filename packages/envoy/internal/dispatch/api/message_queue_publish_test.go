package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// INFRA-3740: a targeted message to a session that neither the listener's registry nor its
// known-session store holds - its registry read answers 404 "no live session <id>", or its send
// does - is queued by Dispatch itself. Dispatch publishes on that session's own subject the
// envelope the listener's send route would have stored and records the attempt queued, as the
// listener's own queueing of a stopped session's message is recorded (delivery_queued_test.go).

// newFixedStartFake returns a fake clock that stands still until a test moves it, starting from a
// fixed moment. Use it for rows where nothing stamped from the clock is compared with the
// database's now(), so a test can name each armed deadline exactly without wall-clock drift.
func newFixedStartFake() *clocktest.Fake {
	return clocktest.New(time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC))
}

// newTakeOverWindowServer starts a test server on a fixed-start fake clock with the production
// listenerTakeoverWindow, returning the fake beside newTestServer's results so callers of
// answerAfterTakeoverWindow and awaitBackoff always run the window those helpers expect.
func newTakeOverWindowServer(t testing.TB, options testServerOptions) (http.Handler, *store.Store, Deps, *clocktest.Fake) {
	t.Helper()
	fake := newFixedStartFake()
	options.clock = fake
	options.takeoverWindow = listenerTakeoverWindow
	handler, database, deps := newTestServer(t, options)
	return handler, database, deps, fake
}

// awaitBackoff waits until the sender's retry backoff for at is armed on fake, failing at once if
// answered delivers an early response inside listenerTakeoverWindow. Each backoff is at most
// takeoverMaxBackoff (2 s), strictly shorter than the listener client's 5 s CallWindow, and is
// armed only after the prior listener call has closed its response body and cancelled its
// CallWindow timer; waiting for the exact backoff moment and setting fake to it therefore never
// fires a CallWindow timer.
func awaitBackoff(
	t *testing.T,
	fake *clocktest.Fake,
	answered <-chan *httptest.ResponseRecorder,
	first, at time.Time,
) {
	t.Helper()
	testwait.Until(t, "the sender's wait before its next try, armed for "+at.Format(time.RFC3339Nano), func() ([]time.Time, bool) {
		select {
		case response := <-answered:
			t.Fatalf("the request answered %d %s with the fake %v after its first try, before its try at %v, inside the take-over window of %v",
				response.Code, response.Body.String(), fake.Now().Sub(first), at.Sub(first), listenerTakeoverWindow)
		default:
		}
		armed := fake.Armed()
		return armed, slices.ContainsFunc(armed, at.Equal)
	})
}

// answerAfterTakeoverWindow runs request on a goroutine of its own, moves fake through every
// backoff of listenerTakeoverWindow that the sender arms on a retryable failure, and returns the
// response once the window runs out. Its server comes from newTakeOverWindowServer, which sets
// listenerTakeoverWindow on fake.
func answerAfterTakeoverWindow(
	t *testing.T,
	fake *clocktest.Fake,
	request func() *httptest.ResponseRecorder,
) *httptest.ResponseRecorder {
	t.Helper()
	first := fake.Now()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- request()
	}()
	at, backoff, tries := first, takeoverFirstBackoff, 1
	for at.Sub(first)+backoff <= listenerTakeoverWindow {
		at = at.Add(backoff)
		awaitBackoff(t, fake, answered, first, at)
		fake.Set(at)
		backoff = min(2*backoff, takeoverMaxBackoff)
		tries++
	}
	return testwait.Receive(t, fmt.Sprintf("the request's answer after its %d tries in the take-over window", tries), answered)
}

// listenerSendBody is the body of a send Dispatch made to the listener, as its route reads it.
type listenerSendBody struct {
	TargetSession  string          `json:"target_session"`
	Source         string          `json:"source"`
	Message        string          `json:"message"`
	Payload        *string         `json:"payload"`
	IdempotencyKey string          `json:"idempotency_key"`
	Urgency        string          `json:"urgency"`
	ExpectsReply   json.RawMessage `json:"expects_reply"`
}

// sendFindsNoSessionListener is a listener whose registry holds s1 live, taking every mode, and
// whose send answers 404 "no live session s1": the session's record went between the two reads.
// It records the body of every send it was asked.
func sendFindsNoSessionListener(t *testing.T) (*httptest.Server, func() []listenerSendBody) {
	t.Helper()
	var mu sync.Mutex
	var sends []listenerSendBody
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			_, _ = w.Write([]byte(`{"session_id":"s1","title":"planner","capabilities":["aside","btw","steer"]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var body listenerSendBody
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode the listener send: %v", err)
			}
			mu.Lock()
			sends = append(sends, body)
			mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no live session s1","state":"gone"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	t.Cleanup(listener.Close)
	return listener, func() []listenerSendBody {
		mu.Lock()
		defer mu.Unlock()
		return append([]listenerSendBody(nil), sends...)
	}
}

// A deployment with no bus to publish on - NATS disabled, no test hooks - records a targeted
// message to a session no store of the listener's holds failed, as it did before Dispatch queued
// any, from the registry's 404 and from the send's alike.
func TestATargetedMessageWithNoPublisherFails(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		listener func(t *testing.T) *httptest.Server
	}{
		{name: "the registry holds no record", listener: func(t *testing.T) *httptest.Server {
			live := false
			sent := []map[string]any{}
			listener := sessionListener(t, &live, &sent)
			t.Cleanup(listener.Close)
			return listener
		}},
		{name: "the send finds no record", listener: func(t *testing.T) *httptest.Server {
			listener, _ := sendFindsNoSessionListener(t)
			return listener
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, _, _, fake := newTakeOverWindowServer(t, testServerOptions{
				envoyURL: tc.listener(t).URL, noAgentPublisher: true,
			})
			created := answerAfterTakeoverWindow(t, fake, func() *httptest.ResponseRecorder {
				return postAgentMessage(t, handler, "s1", map[string]any{"body": "Restart the deploy.", "delivery": "steer"}, "alice")
			})
			if created.Code != http.StatusCreated {
				t.Fatalf("direct message: status=%d body=%s", created.Code, created.Body.String())
			}
			attempt := decodeBody[model.Message](t, created).Deliveries
			if len(attempt) != 1 || attempt[0].State != "failed" || attempt[0].Error == nil ||
				*attempt[0].Error != "no live session s1" {
				t.Fatalf("delivery with no publisher = %#v, want it failed with no live session s1", attempt)
			}
		})
	}
}
