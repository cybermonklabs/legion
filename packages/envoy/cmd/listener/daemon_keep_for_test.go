package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// daemonSession is the session of the EXAMPLE project's Legion daemon, which its own broker token
// proves (daemonAnswer).
const daemonSession = "legion-daemon:EXAMPLE"

// TestADaemonsTokenAsksForAKeepTime: a Legion daemon's own broker token may ask Envoy to keep a
// message to a role of its own project for a time it chooses, up to Envoy's one-hour keep
// (keep_for, parseKeepFor). A publish under the daemon's own broker token (daemonCaller) to a role
// of its own project, naming its own session as the sender and asking for 60 minutes, is kept on
// the role's 60-minute lane and answered 202 kept. The controls keep nothing: every token that is
// no daemon's (notDaemonAnswers), whose keep time is refused 403 naming keep_for; the daemon's
// publish under source dispatch, which a keep time from any caller but Dispatch's principal does
// not make Dispatch's own, refused 400 naming source; its keep time above Envoy's one-hour keep,
// refused 400 naming keep_for; its keep time for another project's role, refused 403 naming
// keep_for; and its keep time with no sender session, whose copy would end telling no one, refused
// 404, as such a publish to a role nobody holds is while ENVOY_KEEP_ROLE_WITHOUT_SOURCE_SESSION is
// unset (listenerDeps.keepRoleWithoutSourceSession).
func TestADaemonsTokenAsksForAKeepTime(t *testing.T) {
	t.Parallel()
	rig := newBrokerRig(t)
	const daemonToken = "access-token-of-the-keeping-daemon"
	rig.broker.Says(daemonToken, daemonAnswer("EXAMPLE", "ada@example.com", rig.caller.JKT()))
	controls := notDaemonAnswers(rig.caller.JKT())
	for token, answer := range controls {
		rig.broker.Says(token, answer)
	}
	publish := func(t *testing.T, token string, fields map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		body := map[string]any{"message": "a notice for the role's next holder", "keep_for": "60m", "source_session": daemonSession}
		for key, value := range fields {
			if value == nil {
				delete(body, key)
				continue
			}
			body[key] = value
		}
		recorder := httptest.NewRecorder()
		rig.handler.ServeHTTP(recorder, brokerTokenRequest(t, rig.caller, http.MethodPost, "/v1/messages/publish", token, messageJSON(t, body, nil)))
		return recorder
	}
	topic := func(role string) map[string]any { return map[string]any{"topic": contracts.RoleTopicPrefix + role} }
	with := func(fields map[string]any, key string, value any) map[string]any {
		fields[key] = value
		return fields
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
	refused := func(t *testing.T, answer *httptest.ResponseRecorder, status int, field, role string) {
		t.Helper()
		requireFieldRefusal(t, answer, status, field)
		if _, ok := kept(t, role); ok {
			t.Fatalf("role %s's 60-minute lane holds a copy after a refused keep time", role)
		}
		assertNothingKept(t, rig.deps.client, role)
	}

	t.Run("the daemon's notice is kept for the time it asks", func(t *testing.T) {
		const role = "legion-example-keep-for-daemon"
		answer := publish(t, daemonToken, topic(role))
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
		const role = "legion-example-keep-for-daemon-as-dispatch"
		refused(t, publish(t, daemonToken, with(topic(role), "source", "dispatch")), http.StatusBadRequest, "source", role)
	})
	t.Run("the daemon's keep time is held to Envoy's hour", func(t *testing.T) {
		const role = "legion-example-keep-for-daemon-past-the-hour"
		refused(t, publish(t, daemonToken, with(topic(role), "keep_for", "61m")), http.StatusBadRequest, "keep_for", role)
	})
	t.Run("the daemon's keep time reaches no other project's role", func(t *testing.T) {
		const role = "legion-other-keep-for-daemon"
		refused(t, publish(t, daemonToken, topic(role)), http.StatusForbidden, "keep_for", role)
	})
	t.Run("the daemon's keep time with no sender session tells nobody and is refused", func(t *testing.T) {
		const role = "legion-example-keep-for-daemon-untold"
		answer := publish(t, daemonToken, with(topic(role), "source_session", nil))
		if answer.Code != http.StatusNotFound {
			t.Fatalf("the daemon's publish with keep_for and no source_session = %d %s, want 404: its copy would end telling no one", answer.Code, answer.Body.String())
		}
		if _, ok := kept(t, role); ok {
			t.Fatalf("role %s's 60-minute lane holds a copy of a publish no sender would hear the end of", role)
		}
		assertNothingKept(t, rig.deps.client, role)
	})
	for token := range controls {
		t.Run("a keep time under "+token+" is refused", func(t *testing.T) {
			role := "keep-for-control-" + token
			refused(t, publish(t, token, with(topic(role), "source_session", nil)), http.StatusForbidden, "keep_for", role)
		})
	}
}

// TestADaemonsKeptCopyEndsWithItsOwnDeadLetter: a copy the listener kept for a time a Legion
// daemon's token asked for, which no session took within that time, is the daemon's own, a copy that
// names the daemon's session as its sender: it ends with one dead letter on the daemon's report
// subject (bus.LegionReportSubject), which the stream captures, and the expiry subject Dispatch
// reads holds no notice for it. It is not counted as one whose end told no one
// (envoy_role_kept_expired_unaccounted_total). The
// control is TestARoleSendKeepsForTheTimeItAsks, whose copy kept for a time Dispatch's principal
// chose ends with one expiry notice.
func TestADaemonsKeptCopyEndsWithItsOwnDeadLetter(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	listener := rig.listeners[0]
	broker := ciphertokentest.NewStubBroker(t)
	accountFile := filepath.Join(t.TempDir(), "account-token")
	if err := os.WriteFile(accountFile, []byte("listener-account-token\n"), 0o600); err != nil {
		t.Fatalf("write the listener's own account token: %v", err)
	}
	tokens := newBrokerTokens(listenerBrokerConfig{BrokerURL: broker.Server.URL, AccountTokenFile: accountFile, Origin: listenerBrokerOrigin})
	if err := tokens.open(t.Context(), rig.client().Conn, 1, withSpentProofRequestWait(untilGiveUp(t))); err != nil {
		t.Fatalf("open the spent-proof bucket: %v", err)
	}
	caller := ciphertokentest.NewCaller(t)
	const daemonToken = "access-token-of-the-keeping-daemon"
	broker.Says(daemonToken, daemonAnswer("EXAMPLE", "ada@example.com", caller.JKT()))
	mux := messageRoutesMux(t, listener.route, newClusterIssuer(t), tokens)
	rig.moveClock(0)

	const role = "legion-example-keep-for-daemon-end"
	body := mustJSON(t, map[string]any{"topic": contracts.RoleTopicPrefix + role, "message": "a notice for the role's next holder",
		"keep_for": "60m", "source_session": daemonSession})
	answer := httptest.NewRecorder()
	mux.ServeHTTP(answer, brokerTokenRequest(t, caller, http.MethodPost, "/v1/messages/publish", daemonToken, string(body)))
	var kept hourAnswer
	if err := json.Unmarshal(answer.Body.Bytes(), &kept); err != nil || answer.Code != http.StatusAccepted || !kept.Kept {
		t.Fatalf("the daemon's publish with keep_for 60m = %d %s (%v), want 202 kept", answer.Code, answer.Body.String(), err)
	}
	copies := rig.stored("notifications.envoy.kept.for.60.role." + role)
	if len(copies) != 1 {
		t.Fatalf("the 60-minute lane holds %d copies, want the daemon's one", len(copies))
	}
	rig.settle(role)
	rig.holdClock(copies[0].Time.Add(time.Hour + time.Minute))
	sweepAgain(t, listener.cfg, newKeptRoleSweep())

	if notices := rig.expiryNotices(role); len(notices) != 0 {
		t.Fatalf("the expiry subject holds %d notices for the daemon's copy, want none: Dispatch answers for no copy of a daemon's", len(notices))
	}
	if letters := rig.deadLetters(daemonSession, kept.EventID); len(letters) != 1 {
		t.Fatalf("%s's report subject holds %d dead letters of event %s, want one: the copy is the daemon's own", daemonSession, len(letters), kept.EventID)
	}
	drops := rig.lines(hourDropLine, map[string]any{"role": role})
	if len(drops) != 1 || drops[0]["level"] != "WARN" || drops[0]["kept_by"] != "listener" || drops[0]["source_session"] != daemonSession {
		t.Fatalf("the drop lines are %v, want one at WARN kept by the listener for sender %s", drops, daemonSession)
	}
	if untold := rig.count(hourExpiredUnaccounted); untold != 0 {
		t.Fatalf("%s is %d, want 0: the daemon's session is told of the copy's end", hourExpiredUnaccounted, untold)
	}
}
