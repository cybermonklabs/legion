package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A session's two stop requests are carried out once the listener holds them, whether or not
// their caller is still there for the answer. That caller is a plugin whose process is exiting:
// it hands back its role claims (POST /v1/interests/unsubscribe, naming its process), then sends
// its deregistration (DELETE /v1/sessions/<id>), waits a bounded moment for the answers, and
// goes, and each request's context ends with it. While the broker-token check ran on that
// context, a stop whose caller went before the spent-proof create answered was refused 503 with
// reason=check_failed (or with reason=unavailable before the introspection answered): the record
// stood, so the session read live for the whole live window with nothing behind it, and the role
// claim stood until its last renewal was as old.
//
// Each row cancels the request's context before the listener reads the request, which is the
// earliest a caller can go. In a warm row the verifier holds the token's introspection already,
// so the call the check makes on the request's context is the spent-proof create alone: the
// refusal reason=check_failed a deployed listener logged for a plugin's stop. In the cold row the
// introspection runs on that context too. The control is a write that is no stop, with a warm
// token and the same cancelled context: it is still refused check_failed, so the rows'
// cancellation reaches the check, and the stop requests are the ones carried past it
// (stopOutlivesItsCaller).
func TestAStopWhoseCallerHungUpIsStillCarriedOut(t *testing.T) {
	t.Parallel()
	rig := newBrokerRig(t)

	// hungUp serves the request a caller that has already gone sent, whose context is cancelled,
	// and answers what the listener wrote to it.
	hungUp := func(t *testing.T, method, token, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		recorder := httptest.NewRecorder()
		rig.handler.ServeHTTP(recorder, brokerTokenRequest(t, rig.caller, method, path, token, body).WithContext(ctx))
		return recorder
	}
	// session registers a session whose token the broker answers for, and answers that token;
	// with warm, the verifier introspects the token once, on a request whose caller waits for its
	// answer, so the cache holds the answer the next request on the token reads.
	session := func(t *testing.T, id string, warm bool) string {
		t.Helper()
		token := "access-token-of-" + id
		rig.broker.Says(token, sessionAnswer(id, "ada@example.com", rig.caller.JKT()))
		rig.register(t, id)
		if warm {
			if answer := rig.call(t, rig.handler, http.MethodGet, token, "/v1/sessions", ""); answer.Code != http.StatusOK {
				t.Fatalf("GET /v1/sessions to warm the verifier's cache: status %d, body %s", answer.Code, answer.Body.String())
			}
		}
		return token
	}
	// carriedOut fails unless the stop answered 200 and wrote no rejection line.
	carriedOut := func(t *testing.T, what string, answer *httptest.ResponseRecorder, logged, token string) {
		t.Helper()
		if answer.Code != http.StatusOK {
			t.Fatalf("%s whose caller hung up answered %d (%s), want 200 and the stop carried out; logged: %s",
				what, answer.Code, strings.TrimSpace(answer.Body.String()), logged)
		}
		assertBrokerRejectionLog(t, logged, "", token, "")
	}

	for _, row := range []struct {
		name, session string
		warm          bool
	}{
		{name: "deregistration, warm", session: "ses_stop_hung_up_warm", warm: true},
		{name: "deregistration, cold", session: "ses_stop_hung_up_cold"},
	} {
		t.Run(row.name, func(t *testing.T) {
			token := session(t, row.session, row.warm)

			before := rig.logs.Len()
			answer := hungUp(t, http.MethodDelete, token, "/v1/sessions/"+row.session, "")
			carriedOut(t, "the stop of "+row.session, answer, rig.logs.String()[before:], token)
			testwait.Eventually(t, row.session+" gone from the session registry", func() bool {
				_, err := rig.deps.sessions.Get(row.session)
				return err != nil
			})
		})
	}

	t.Run("role release, warm", func(t *testing.T) {
		const (
			id       = "ses_stop_hung_up_release"
			role     = "hung-up-release"
			instance = "process-of-the-hung-up-release"
		)
		token := session(t, id, true)
		if _, _, err := rig.deps.registry.SetRoleWithPrevious(testwait.Context(t),
			store.RoleClaimRequest{SessionID: id, MachineID: "test-machine", ClientInstanceID: instance, Role: role}); err != nil {
			t.Fatalf("claim %s for %s: %v", role, id, err)
		}

		before := rig.logs.Len()
		answer := hungUp(t, http.MethodPost, token, "/v1/interests/unsubscribe",
			`{"session_id":"`+id+`","topics":["`+contracts.RoleTopicPrefix+role+`"],"client_instance_id":"`+instance+`"}`)
		carriedOut(t, "the hand-back of "+role+" by "+id, answer, rig.logs.String()[before:], token)
		if holder, err := rig.deps.registry.RoleHolder(role); err != nil || holder != "" {
			t.Fatalf("%s's holder after the hand-back whose caller hung up = %q, %v; want none", role, holder, err)
		}
	})

	t.Run("control: a write that is no stop still ends with its caller", func(t *testing.T) {
		const id = "ses_stop_hung_up_control"
		token := session(t, id, true)

		before := rig.logs.Len()
		answer := hungUp(t, http.MethodPost, token, "/v1/interests/subscribe",
			`{"session_id":"`+id+`","topics":["notifications.github.rig"],"delivery":{"consumer":true,"epoch":"rig"}}`)
		if answer.Code != http.StatusServiceUnavailable {
			t.Fatalf("a subscribe whose caller hung up answered %d (%s), want the 503 of a check that could not run",
				answer.Code, strings.TrimSpace(answer.Body.String()))
		}
		assertBrokerRejectionLog(t, rig.logs.String()[before:], brokerTokenCheckFailed, token, "")
	})
}
