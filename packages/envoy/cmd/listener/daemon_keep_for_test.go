package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestADaemonsTokenAsksForAKeepTime: the Legion daemon publishes each notice to its recipient's role
// with a keep time (keep_for), so Envoy keeps the notice for the role's next holder for the time the
// daemon's notice core waits on it, and the daemon keeps no message of its own. A publish under the
// daemon's own broker token (daemonCaller) asking for 60 minutes is kept on the role's 60-minute
// lane and answered 202 kept. The controls are every token that is no daemon's (notDaemonAnswers),
// whose keep time is refused 403 naming keep_for, as before, and the daemon's own publish under
// source dispatch, which a keep time from any caller but Dispatch's principal does not make
// Dispatch's own: it is refused 400 naming source. Neither keeps anything.
func TestADaemonsTokenAsksForAKeepTime(t *testing.T) {
	t.Parallel()
	rig := newBrokerRig(t)
	const daemonToken = "access-token-of-the-keeping-daemon"
	rig.broker.Says(daemonToken, daemonAnswer("EXAMPLE", "ada@example.com", rig.caller.JKT()))
	controls := notDaemonAnswers(rig.caller.JKT())
	for token, answer := range controls {
		rig.broker.Says(token, answer)
	}
	publishAs := func(t *testing.T, token, role, source string) *httptest.ResponseRecorder {
		t.Helper()
		fields := map[string]any{"topic": contracts.RoleTopicPrefix + role, "message": "a notice for the role's next holder", "keep_for": "60m"}
		if source != "" {
			fields["source"] = source
		}
		recorder := httptest.NewRecorder()
		rig.handler.ServeHTTP(recorder, brokerTokenRequest(t, rig.caller, http.MethodPost, "/v1/messages/publish", token, messageJSON(t, fields, nil)))
		return recorder
	}
	publish := func(t *testing.T, token, role string) *httptest.ResponseRecorder {
		t.Helper()
		return publishAs(t, token, role, "")
	}
	kept := func(t *testing.T, role string) (bus.StoredMessage, bool) {
		t.Helper()
		stored, err := rig.deps.client.LastStoredMessage(testwait.Context(t), bus.KeptRoleForSubject(time.Hour, role))
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			return bus.StoredMessage{}, false
		}
		if err != nil {
			t.Fatalf("read role %s's 60-minute kept lane: %v", role, err)
		}
		return stored, true
	}

	t.Run("the daemon's notice is kept for the time it asks", func(t *testing.T) {
		const role = "keep-for-daemon"
		answer := publish(t, daemonToken, role)
		var body hourAnswer
		if err := json.Unmarshal(answer.Body.Bytes(), &body); answer.Code != http.StatusAccepted || err != nil || !body.Kept {
			t.Fatalf("the daemon's publish with keep_for 60m = %d %s (%v), want 202 kept", answer.Code, answer.Body.String(), err)
		}
		stored, ok := kept(t, role)
		if !ok || stored.Keep.For != time.Hour {
			t.Fatalf("role %s's 60-minute lane holds %+v (%t), want the daemon's notice kept for an hour", role, stored.Keep, ok)
		}
	})
	t.Run("the daemon's keep time takes no source dispatch", func(t *testing.T) {
		const role = "keep-for-daemon-as-dispatch"
		requireFieldRefusal(t, publishAs(t, daemonToken, role, "dispatch"), http.StatusBadRequest, "source")
		if _, ok := kept(t, role); ok {
			t.Fatalf("role %s's 60-minute lane holds a copy of a daemon's publish under source dispatch", role)
		}
		assertNothingKept(t, rig.deps.client, role)
	})
	for token := range controls {
		t.Run("a keep time under "+token+" is refused", func(t *testing.T) {
			role := "keep-for-control-" + token
			requireFieldRefusal(t, publish(t, token, role), http.StatusForbidden, "keep_for")
			if _, ok := kept(t, role); ok {
				t.Fatalf("role %s's 60-minute lane holds a copy after a refused keep time", role)
			}
			assertNothingKept(t, rig.deps.client, role)
		})
	}
}
