package agentloop

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
)

func TestBeforeEachAttemptStopsRetryAfterFirstSend(t *testing.T) {
	t.Parallel()
	for _, guarded := range []bool{true, false} {
		t.Run(map[bool]string{true: "guarded", false: "other callers"}[guarded], func(t *testing.T) {
			base := &recordingBase{statuses: []int{http.StatusServiceUnavailable, http.StatusOK}}
			stopped := errors.New("stop committed")
			checks := 0
			transport := &modelTransport{base: base, kind: AnthropicMessages, clock: clock.Real(), end: time.Now().Add(time.Minute), token: func(context.Context) (string, error) { return "token", nil }}
			if guarded {
				transport.beforeAttempt = func(context.Context) error {
					checks++
					if len(base.bodies) > 0 {
						return stopped
					}
					return nil
				}
			}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://example.invalid", strings.NewReader(`{}`))
			if err != nil {
				t.Fatal(err)
			}
			resp, err := transport.RoundTrip(req)
			if resp != nil {
				resp.Body.Close()
			}
			if guarded {
				if !errors.Is(err, stopped) || len(base.bodies) != 1 || checks != 2 {
					t.Fatalf("guarded send: %d provider requests, %d checks, %v; want the first request and a refused retry", len(base.bodies), checks, err)
				}
			} else if err != nil || len(base.bodies) != 2 || resp.StatusCode != http.StatusOK {
				t.Fatalf("unguarded send: %d provider requests, %v; want the normal retry", len(base.bodies), err)
			}
		})
	}
}

func TestCallReturnsThePerAttemptRefusal(t *testing.T) {
	t.Parallel()
	s := newStandIn(t, reply{
		status:  http.StatusServiceUnavailable,
		headers: map[string]string{"Retry-After": "0"},
		body:    []byte(`{"type":"error","error":{"type":"api_error","message":"overloaded"}}`),
	})
	req := callRequest(t, s, AnthropicMessages)
	refused := errors.New("stop committed")
	checks := 0
	req.BeforeAttempt = func(context.Context) error {
		checks++
		if len(s.requests()) != 0 {
			return refused
		}
		return nil
	}
	_, err := Call(t.Context(), req)
	if !errors.Is(err, refused) || len(s.requests()) != 1 || checks != 2 {
		t.Fatalf("Call returned %v after %d sends and %d checks; want the first send and refused retry", err, len(s.requests()), checks)
	}
}
