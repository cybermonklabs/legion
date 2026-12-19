package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A session's deregistration is carried out once the listener holds the request, whether or not
// its caller is still there for the answer. That caller is a plugin whose process is exiting: it
// sends DELETE /v1/sessions/<id>, waits a bounded moment for the answer, and goes, and the
// request's context ends with it. While the broker-token check ran on that context, a stop whose
// caller went before the spent-proof create answered was refused 503 with reason=check_failed (or
// with reason=unavailable before the introspection answered), the record stood, and the session
// read live for the whole live window with nothing behind it.
//
// Each row cancels the request's context before the listener reads the request, which is the
// earliest a caller can go. In the warm row the verifier holds the token's introspection already,
// so the call the check makes on the request's context is the spent-proof create alone: the
// refusal reason=check_failed a deployed listener logged for a plugin's stop. In the cold row the
// introspection runs on that context too. The control is a write that is no stop, with the same
// warm token and the same cancelled context: it is still refused check_failed, so the rows'
// cancellation reaches the check, and the stop is the one request carried past it
// (sessionStopOutlivesItsCaller).
func TestADeregistrationWhoseCallerHungUpStillRemovesTheSession(t *testing.T) {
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
	// warm has the verifier introspect token once, on a request whose caller waits for its
	// answer, so the cache holds the answer the next request on the token reads.
	warm := func(t *testing.T, token string) {
		t.Helper()
		if answer := rig.call(t, rig.handler, http.MethodGet, token, "/v1/sessions", ""); answer.Code != http.StatusOK {
			t.Fatalf("GET /v1/sessions to warm the verifier's cache: status %d, body %s", answer.Code, answer.Body.String())
		}
	}

	for _, row := range []struct {
		name, session string
		warm          bool
	}{
		{name: "warm", session: "ses_stop_hung_up_warm", warm: true},
		{name: "cold", session: "ses_stop_hung_up_cold"},
	} {
		t.Run(row.name, func(t *testing.T) {
			token := "access-token-of-" + row.session
			rig.broker.Says(token, sessionAnswer(row.session, "ada@example.com", rig.caller.JKT()))
			rig.register(t, row.session)
			if row.warm {
				warm(t, token)
			}

			before := rig.logs.Len()
			answer := hungUp(t, http.MethodDelete, token, "/v1/sessions/"+row.session, "")
			logged := rig.logs.String()[before:]
			if answer.Code != http.StatusOK {
				t.Fatalf("the stop of %s whose caller hung up answered %d (%s), want 200 and its record deleted; logged: %s",
					row.session, answer.Code, strings.TrimSpace(answer.Body.String()), logged)
			}
			assertBrokerRejectionLog(t, logged, "", token, "")
			testwait.Eventually(t, row.session+" gone from the session registry", func() bool {
				_, err := rig.deps.sessions.Get(row.session)
				return err != nil
			})
		})
	}

	t.Run("control: a write that is no stop still ends with its caller", func(t *testing.T) {
		const session = "ses_stop_hung_up_control"
		token := "access-token-of-" + session
		rig.broker.Says(token, sessionAnswer(session, "ada@example.com", rig.caller.JKT()))
		rig.register(t, session)
		warm(t, token)

		before := rig.logs.Len()
		answer := hungUp(t, http.MethodPost, token, "/v1/interests/unsubscribe",
			`{"session_id":"`+session+`","topics":["notifications.github.rig"]}`)
		if answer.Code != http.StatusServiceUnavailable {
			t.Fatalf("an unsubscribe whose caller hung up answered %d (%s), want the 503 of a check that could not run",
				answer.Code, strings.TrimSpace(answer.Body.String()))
		}
		assertBrokerRejectionLog(t, rig.logs.String()[before:], brokerTokenCheckFailed, token, "")
		if _, err := rig.deps.sessions.Get(session); err != nil {
			t.Fatalf("%s's record is gone after a refused unsubscribe: %v", session, err)
		}
	})
}
