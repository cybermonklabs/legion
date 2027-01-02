package notify

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestA413TellsTheListenersReasonApartFromTheWaysRefusal publishes to a listener stand-in that
// answers 413 with and without a reason of the listener's. A 413 whose body carries the listener's
// reason is a refusal of the message itself (ErrMessageRefused) and is no ErrRequestTooLarge,
// whose holder the outbox marks as failing for what it holds. A 413 with no reason of the
// listener's, as a proxy on the way answers it, is ErrRequestTooLarge and no ErrMessageRefused.
// The controls are answers other than 413: neither reading holds for them.
func TestA413TellsTheListenersReasonApartFromTheWaysRefusal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		status         int
		body           string
		tooLarge       bool
		messageRefused bool
		kept           bool
	}{
		{name: "a 413 that carries the listener's reason", status: http.StatusRequestEntityTooLarge,
			body: `{"error":"bus: the message is too large: nats: maximum payload exceeded"}`, messageRefused: true},
		{name: "a kept publish answered 413 with the listener's reason", status: http.StatusRequestEntityTooLarge,
			body: `{"error":"bus: the message is too large: nats: maximum payload exceeded"}`, messageRefused: true, kept: true},
		{name: "a 413 from a proxy on the way, not JSON", status: http.StatusRequestEntityTooLarge,
			body: `<html>413 Request Entity Too Large</html>`, tooLarge: true},
		{name: "a 413 whose JSON names no reason", status: http.StatusRequestEntityTooLarge, body: `{}`, tooLarge: true},
		{name: "a 413 whose JSON reason is empty", status: http.StatusRequestEntityTooLarge, body: `{"error":""}`, tooLarge: true},
		{name: "a kept publish answered 413 by a proxy", status: http.StatusRequestEntityTooLarge,
			body: `<html>413 Request Entity Too Large</html>`, tooLarge: true, kept: true},
		{name: "control: a 400 with no reason", status: http.StatusBadRequest, body: `{}`},
		{name: "control: a listener whose bus does not answer", status: http.StatusServiceUnavailable,
			body: `{"error":"envoy: the message bus did not answer: nats: timeout"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			publisher := New(server.URL, "")
			send := publisher.Publish
			if tc.kept {
				send = publisher.PublishKept
			}
			_, err := send(context.Background(), RoleTopicPrefix+"legion-demo-demo-1-architect", "demo notice", map[string]string{"project": "DEMO"}, "legion-outbox:9")
			if err == nil {
				t.Fatalf("publish answered %d gave no error", tc.status)
			}
			var refused ErrMessageRefused
			if got := errors.As(err, &refused); got != tc.messageRefused {
				t.Errorf("errors.As(%v, ErrMessageRefused) = %t, want %t", err, got, tc.messageRefused)
			}
			if got := errors.Is(err, ErrRequestTooLarge); got != tc.tooLarge {
				t.Errorf("errors.Is(%v, ErrRequestTooLarge) = %t, want %t", err, got, tc.tooLarge)
			}
		})
	}
}
