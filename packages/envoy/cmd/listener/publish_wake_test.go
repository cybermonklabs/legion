package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestPublishWakeCarried holds the send and publish routes to the wake flag a client writes: the
// envelope they publish carries the flag as written, and a request without one publishes an
// envelope without one, which its recipient reads as wake.
func TestPublishWakeCarried(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	registry, sessions := setupSessionsTest(t, nil, []string{"ses_wake_target"})
	state := &listenerDeps{client: client, registry: registry, sessions: sessions}
	const topic = "notifications.team.example-team.wake-carried"
	agent := contracts.LegacyAgentSubject("ses_wake_target")
	for _, tc := range []struct {
		name, path, body, subject, want string
	}{
		{
			name: "a send writing wake false", path: "/v1/messages/send", subject: agent, want: `false`,
			body: `{"target_session":"ses_wake_target","message":"hello","wake":false,"idempotency_key":"wake-send-false"}`,
		},
		{
			name: "a send writing wake true", path: "/v1/messages/send", subject: agent, want: `true`,
			body: `{"target_session":"ses_wake_target","message":"hello","wake":true,"idempotency_key":"wake-send-true"}`,
		},
		{
			name: "a send writing no wake", path: "/v1/messages/send", subject: agent, want: ``,
			body: `{"target_session":"ses_wake_target","message":"hello","idempotency_key":"wake-send-absent"}`,
		},
		{
			name: "a publish writing wake false", path: "/v1/messages/publish", subject: topic, want: `false`,
			body: `{"topic":"` + topic + `","message":"hello","wake":false}`,
		},
		{
			name: "a publish writing wake true", path: "/v1/messages/publish", subject: topic, want: `true`,
			body: `{"topic":"` + topic + `","message":"hello","wake":true}`,
		},
		{
			name: "a publish writing no wake", path: "/v1/messages/publish", subject: topic, want: ``,
			body: `{"topic":"` + topic + `","message":"hello"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probe, err := client.Conn.SubscribeSync(tc.subject)
			if err != nil {
				t.Fatalf("subscribe %s: %v", tc.subject, err)
			}
			t.Cleanup(func() { _ = probe.Unsubscribe() })
			if err := client.Conn.Flush(); err != nil {
				t.Fatalf("flush the probe on %s: %v", tc.subject, err)
			}
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			if tc.path == "/v1/messages/send" {
				sendHandler(state, logging.New("test")).ServeHTTP(recorder, request)
			} else {
				publishHandler(state, logging.New("test")).ServeHTTP(recorder, request)
			}
			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body = %s", recorder.Code, recorder.Body.String())
			}
			if answered := rawJSONField(t, recorder.Body.Bytes(), "wake"); answered != tc.want {
				t.Errorf("answered wake = %s, want %s; body = %s", shownWake(answered), shownWake(tc.want), recorder.Body.String())
			}
			message, err := probe.NextMsgWithContext(testwait.Context(t))
			if err != nil {
				t.Fatalf("read the envelope on %s: %v", tc.subject, err)
			}
			if wire := rawJSONField(t, message.Data, "wake"); wire != tc.want {
				t.Fatalf("the envelope on %s carries wake %s, want %s: %s", tc.subject, shownWake(wire), shownWake(tc.want), message.Data)
			}
		})
	}
}

// shownWake names a raw wake value as a failure reads it; "" is a body with no wake key.
func shownWake(raw string) string {
	if raw == "" {
		return "no wake key"
	}
	return raw
}
