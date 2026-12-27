package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestAKeepTheStreamKnowsIsNotRefusedWhileItsCopyOrCursorCannotBeRead(t *testing.T) {
	t.Parallel()
	const principal = "system:serviceaccount:dispatch:example-dispatch"
	for _, route := range []struct {
		name string
		body func(role string) map[string]any
	}{
		{"publish", func(role string) map[string]any {
			return map[string]any{"topic": contracts.RoleTopicPrefix + role, "source": "agent", "source_session": "ses_keep_unread_sender"}
		}},
		{"send", func(role string) map[string]any {
			return map[string]any{"target_session": "ses_keep_unread_target", "role": role, "source": "agent", "source_session": "ses_keep_unread_sender"}
		}},
	} {
		for _, unread := range []struct {
			name    string
			kind    bustest.ReadKind
			subject func(role string) string
		}{
			{"copy", bustest.NextRead, func(string) string { return bus.KeptTopicPrefix + ">" }},
			{"cursor", bustest.LastRead, bus.KeptRoleCursorSubject},
		} {
			t.Run(route.name+"/"+unread.name, func(t *testing.T) {
				t.Parallel()
				reads, harness, _, _ := unreadableOwnerHarness(t)
				deps := withPublishRoute(t, harness.publishDeps(t))
				useDispatchPrincipal(deps, principal)
				role := "keep-unread-" + route.name + "-" + unread.name
				if _, err := harness.client.PublishCursorAt(testwait.Context(t), bus.KeptRoleCursorSubject(role), []byte(`{"kept":0}`), 0); err != nil {
					t.Fatalf("write the lane's cursor: %v", err)
				}
				routes := http.NewServeMux()
				routes.Handle("/v1/messages/publish", publishHandler(deps, logging.New("test")))
				routes.Handle("/v1/messages/send", sendHandler(deps, logging.New("test")))
				fields := route.body(role)
				fields["message"], fields["idempotency_key"] = "for whoever holds the role next", uuid.NewString()
				encoded, err := json.Marshal(fields)
				if err != nil {
					t.Fatal(err)
				}
				call := func() *httptest.ResponseRecorder {
					request := postJSON("/v1/messages/"+route.name, string(encoded))
					if route.name == "send" {
						request = request.WithContext(withVerifiedPrincipal(request.Context(), principal))
					}
					recorder := httptest.NewRecorder()
					routes.ServeHTTP(recorder, request)
					return recorder
				}
				kept := func(what string) (answer struct {
					EventID   string `json:"event_id"`
					Kept      bool   `json:"kept"`
					Duplicate bool   `json:"duplicate"`
				}) {
					t.Helper()
					recorder := call()
					if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil || recorder.Code != http.StatusAccepted || !answer.Kept {
						t.Fatalf("%s: answered %d %s (%v), want 202 kept", what, recorder.Code, recorder.Body.String(), err)
					}
					return answer
				}

				first := kept("the first request")
				reads.Fail(unread.kind, unread.subject(role), -1)
				repeat := call()
				var refusal listenerwire.APIError
				_ = json.Unmarshal(repeat.Body.Bytes(), &refusal)
				if repeat.Code != http.StatusServiceUnavailable || repeat.Header().Get("Retry-After") != "1" || !strings.HasPrefix(refusal.Error, storedCopyUnreadablePrefix) {
					t.Errorf("the repeat whose %s cannot be read is answered %d, Retry-After %q: %s; want 503, Retry-After 1 and an error that begins %q",
						unread.name, repeat.Code, repeat.Header().Get("Retry-After"), repeat.Body.String(), storedCopyUnreadablePrefix)
				}
				if text := fmt.Sprintf("the kept lane of role %s did not store the message", role); strings.Contains(refusal.Error, text) {
					t.Errorf("the repeat's error says %q, although the stream holds the copy: %s", text, refusal.Error)
				}
				reads.Heal()
				if again := kept("the same request once the read answers"); again.EventID != first.EventID || !again.Duplicate {
					t.Errorf("the same request once the read answers names event %s (duplicate %t), want the first copy's %s as a duplicate", again.EventID, again.Duplicate, first.EventID)
				}
			})
		}
	}
}
