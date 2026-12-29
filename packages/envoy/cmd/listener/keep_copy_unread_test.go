package main

import (
	"context"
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

var keepRoutes = []struct {
	name string
	body func(role string) map[string]any
}{
	{"publish", func(role string) map[string]any {
		return map[string]any{"topic": contracts.RoleTopicPrefix + role, "source": "agent", "source_session": "ses_keep_unread_sender"}
	}},
	{"send", func(role string) map[string]any {
		return map[string]any{"target_session": "ses_keep_unread_target", "role": role, "source": "agent", "source_session": "ses_keep_unread_sender"}
	}},
}

func keepRouteCaller(t *testing.T, deps *listenerDeps, route string, fields map[string]any) func() *httptest.ResponseRecorder {
	t.Helper()
	const principal = "system:serviceaccount:dispatch:example-dispatch"
	useDispatchPrincipal(deps, principal)
	routes := http.NewServeMux()
	routes.Handle("/v1/messages/publish", publishHandler(deps, logging.New("test")))
	routes.Handle("/v1/messages/send", sendHandler(deps, logging.New("test")))
	fields["message"], fields["idempotency_key"] = "for whoever holds the role next", uuid.NewString()
	encoded, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return func() *httptest.ResponseRecorder {
		request := postJSON("/v1/messages/"+route, string(encoded))
		if route == "send" {
			request = request.WithContext(withVerifiedPrincipal(request.Context(), principal))
		}
		recorder := httptest.NewRecorder()
		routes.ServeHTTP(recorder, request)
		return recorder
	}
}

func TestAKeepTooLargeOnceItsCopyHasEndedIsRefusedWithBothFacts(t *testing.T) {
	t.Parallel()
	size := bus.MessageTooLargeError{Size: 2, MaxPayload: 1}
	for _, route := range keepRoutes {
		for _, row := range []struct {
			name   string
			err    error
			resent bool
			status int
			code   string
		}{
			{"too large", &size, false, http.StatusRequestEntityTooLarge, ""},
			{"too large with its origin", &bus.OriginTooLargeError{MessageTooLargeError: size, Origin: contracts.RoleTopicPrefix + "keep-ended"}, false, http.StatusRequestEntityTooLarge, ""},
			{"too large after an attempt of its own that may be stored", &size, true, http.StatusServiceUnavailable, listenerwire.CodeMaybeStored},
		} {
			t.Run(route.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				harness := newListenerDeliveryHarness(t)
				deps := withPublishRoute(t, harness.publishDeps(t))
				keeps := 0
				deps.delivery.keepPublish = func(context.Context, string, contracts.Envelope, string, bus.Keep) (bus.StoredAck, error) {
					keeps++
					if keeps == 1 {
						return bus.StoredAck{Duplicate: true, Resent: row.resent}, nil
					}
					return bus.StoredAck{}, row.err
				}
				answer := keepRouteCaller(t, deps, route.name, route.body("keep-ended"))()
				var body listenerwire.APIError
				_ = json.Unmarshal(answer.Body.Bytes(), &body)
				if keeps != 2 || answer.Code != row.status || body.Code != row.code {
					t.Fatalf("after %d keeps the %s answered %d %s, want %d with code %q after 2", keeps, route.name, answer.Code, answer.Body, row.status, row.code)
				}
				for _, fact := range []string{"the stream already knew this message, and its copy was handed over or has ended", row.err.Error()} {
					if !strings.Contains(body.Error, fact) {
						t.Errorf("the answer says %q, want it to say %q", body.Error, fact)
					}
				}
			})
		}
	}
}

func TestAKeepTheStreamKnowsIsNotRefusedWhileItsCopyOrCursorCannotBeRead(t *testing.T) {
	t.Parallel()
	for _, route := range keepRoutes {
		for _, unread := range []struct {
			name string
			fail func(reads *bustest.UnreadableReads, role string, copied uint64)
		}{
			// A repeat reads the kept copy at the sequence the stream's duplicate answer names.
			{"copy", func(reads *bustest.UnreadableReads, _ string, copied uint64) { reads.FailSequence(copied, -1) }},
			{"cursor", func(reads *bustest.UnreadableReads, role string, _ uint64) {
				reads.Fail(bustest.LastRead, bus.KeptRoleCursorSubject(role), -1)
			}},
		} {
			t.Run(route.name+"/"+unread.name, func(t *testing.T) {
				t.Parallel()
				reads, harness, _, _ := unreadableOwnerHarness(t)
				deps := withPublishRoute(t, harness.publishDeps(t))
				role := "keep-unread-" + route.name + "-" + unread.name
				if _, err := harness.client.PublishCursorAt(testwait.Context(t), bus.KeptRoleCursorSubject(role), []byte(`{"kept":0}`), 0); err != nil {
					t.Fatalf("write the lane's cursor: %v", err)
				}
				call := keepRouteCaller(t, deps, route.name, route.body(role))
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
				copied, err := harness.client.LastStoredMessage(testwait.Context(t), bus.KeptRoleSubject(role))
				if err != nil {
					t.Fatalf("read role %s's kept copy: %v", role, err)
				}
				unread.fail(reads, role, copied.Sequence)
				repeat := call()
				var refusal listenerwire.APIError
				_ = json.Unmarshal(repeat.Body.Bytes(), &refusal)
				if repeat.Code != http.StatusServiceUnavailable || repeat.Header().Get("Retry-After") != "1" || !strings.HasPrefix(refusal.Error, storedCopyUnreadablePrefix) || strings.Contains(refusal.Error, errStoredCopyUnread.Error()) {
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
