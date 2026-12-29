package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAStopWhoseCallerHungUpIsStillCarriedOut(t *testing.T) {
	t.Parallel()
	rig := newBrokerRig(t)

	hungUp := func(t *testing.T, method, token, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		recorder := httptest.NewRecorder()
		rig.handler.ServeHTTP(recorder, brokerTokenRequest(t, rig.caller, method, path, token, body).WithContext(ctx))
		return recorder
	}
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
