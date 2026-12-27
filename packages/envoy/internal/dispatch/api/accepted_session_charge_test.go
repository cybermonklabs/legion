package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/metrics"
)

// TestASessionTheServerAcceptsIsChargedOnEveryPathThatAcceptsIt: a session that a credential
// proving none names, and that the server accepts by the request's own rule, is charged its
// request's database time on each path that answers it: both calls of a keyed write that names
// it in ?session=, the unchanged repeat of a v2 answer and of a v2 decline whose body actor names
// it, and a direct-conversation read by the shared token or by a personal token without the
// person scope that names it in ?session=. Controls: a person's ?session= on a read only picks
// the view, so the person stays charged; and a body actor naming another session than the one a
// broker token proved is not accepted, so the proven session stays charged, on a write it refuses
// and on an unchanged repeat it answers.
//
//nolint:paralleltest // it swaps the default logger (captureLog).
func TestASessionTheServerAcceptsIsChargedOnEveryPathThatAcceptsIt(t *testing.T) {
	type sharesRig struct {
		logged  *logBuffer
		charged *chargeLog
		options testServerOptions
	}
	newRig := func(t *testing.T) sharesRig {
		t.Helper()
		logged := captureLog(t)
		fake := clocktest.New(callerShareStartMinute)
		registry := metrics.New()
		shares, charged := newObservedShares(registry, fake)
		return sharesRig{logged: logged, charged: charged,
			options: testServerOptions{store: flooredStore(t), clock: fake, metrics: registry, shares: shares}}
	}
	jsonRequest := func(t *testing.T, method, target, token string, body any) *http.Request {
		t.Helper()
		var reader *bytes.Reader
		if body != nil {
			encoded, err := json.Marshal(body)
			if err != nil {
				t.Fatalf("encode %s %s: %v", method, target, err)
			}
			reader = bytes.NewReader(encoded)
		} else {
			reader = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, target, reader)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		return req
	}
	const named = "session-the-request-names"

	t.Run("both calls of a keyed write with its session parameter", func(t *testing.T) {
		rig := newRig(t)
		handler, _, _, _ := newRegisteredTestServer(t, rig.options)
		issue := createInteractionIssue(t, handler, "ACT", "A keyed review names its session", "A spec")
		token := mintPersonalToken(t, handler, "alice", actingTokenName, nil)
		write := func() *http.Request {
			req := jsonRequest(t, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/reviews?session="+named, token.Token,
				map[string]any{"state": "changes_requested", "reason": "Keep the reason"})
			req.Header.Set("Idempotency-Key", "keyed-write-with-a-named-session")
			return req
		}
		measured := measureCharges(handler, rig.logged, rig.charged, "session", http.StatusCreated)
		measured.send(t, write(), named)
		measured.send(t, write(), named)
	})

	for _, unchanged := range []struct {
		name string
		body map[string]any
	}{
		{"an unchanged v2 answer with a body actor", map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil}},
		{"an unchanged v2 decline with a body actor", map[string]any{"state": "declined", "reason": "Not now."}},
	} {
		t.Run(unchanged.name, func(t *testing.T) {
			rig := newRig(t)
			handler, _, _, _ := newRegisteredTestServer(t, rig.options)
			issue := createInteractionIssue(t, handler, "ACT", "A named session answers twice", "A spec")
			token := mintPersonalToken(t, handler, "alice", actingTokenName, nil)
			askID := openAskAs(t, handler, issue.Key, "session-asking", "Which option?")
			state := func() *http.Request {
				body := map[string]any{"actor": map[string]any{"kind": "session", "id": named}}
				for field, value := range unchanged.body {
					body[field] = value
				}
				return jsonRequest(t, http.MethodPut, "/api/v2/asks/"+askID+"/state", token.Token, body)
			}
			measured := measureCharges(handler, rig.logged, rig.charged, "session", http.StatusOK)
			measured.send(t, state(), named)
			measured.send(t, state(), named)
		})
	}

	t.Run("the shared token reading a direct conversation as its session", func(t *testing.T) {
		rig := newRig(t)
		handler, _, root, _, _ := directConversationOn(t, "alice", rig.options)
		measured := measureCharges(handler, rig.logged, rig.charged, "session", http.StatusOK)
		measured.send(t, jsonRequest(t, http.MethodGet, "/api/v1/messages/"+root.ID+"?session=s1", "agent-token", nil), "s1")
	})

	t.Run("a personal token without the person scope reading a direct conversation as its session", func(t *testing.T) {
		rig := newRig(t)
		handler, _, root, _, _ := directConversationOn(t, "alice", rig.options)
		token := mintPersonalToken(t, handler, "alice", "reader", []string{model.ScopeIssueCreate})
		measured := measureCharges(handler, rig.logged, rig.charged, "session", http.StatusOK)
		measured.send(t, jsonRequest(t, http.MethodGet, "/api/v1/messages/"+root.ID+"?session=s1", token.Token, nil), "s1")
	})

	t.Run("control: a person's session parameter on a direct-conversation read only picks the view", func(t *testing.T) {
		rig := newRig(t)
		handler, _, root, _, _ := directConversationOn(t, "alice", rig.options)
		read := httptest.NewRequest(http.MethodGet, "/api/v1/messages/"+root.ID+"?session=s1", nil)
		read.Header.Set("X-Dispatch-User", "alice")
		measured := measureCharges(handler, rig.logged, rig.charged, "person", http.StatusOK)
		measured.send(t, read, "alice")
	})

	t.Run("control: a body actor naming another session than a broker token proved", func(t *testing.T) {
		rig := newRig(t)
		broker := newBrokerTokenRigOn(t, rig.options)
		issue := createInteractionIssue(t, broker.handler, "ACT", "A body names a session the credential did not prove", "A spec")
		caller := newBrokerCaller(t)
		const token = "a-dev-box-token-whose-body-names-another-session"
		broker.broker.Says(token, personScopedTokenAnswer(caller.jkt))
		askID := openAskAs(t, broker.handler, issue.Key, "session-asking", "Which option?")
		answer := func(actor string) *http.Request {
			body := map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil}
			if actor != "" {
				body["actor"] = map[string]any{"kind": "session", "id": actor}
			}
			return caller.presenting(t, http.MethodPut, "/api/v2/asks/"+askID+"/state", token, body)
		}
		refused := measureCharges(broker.handler, rig.logged, rig.charged, "session", http.StatusForbidden)
		refused.send(t, answer(named), brokerTestSession)
		answered := measureCharges(broker.handler, rig.logged, rig.charged, "session", http.StatusOK)
		answered.send(t, answer(""), brokerTestSession)
		answered.send(t, answer(named), brokerTestSession)
	})
}
