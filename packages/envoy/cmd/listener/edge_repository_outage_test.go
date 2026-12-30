package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestAnEdgeSessionStaysRegisteredThroughARepositoryOutage(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	if !rig.edgeOn() {
		t.Fatal("this row tests an edge listener: ENVOY_EDGE_PROJECTS is set empty")
	}
	const sessionID, control = "ses_edge_outage", "ses_edge_outage_control"
	const pub, privIssues = "notifications.github.acme.pub.>", "notifications.dispatch.issue.PRIV.>"
	token, controlToken := rig.personToken(sessionID, "PRIV"), rig.personToken(control, "PRIV")
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	requireStatus(t, rig.subscribe(t, token, sessionID, pub), http.StatusOK, "the registration following acme/pub")
	requireStatus(t, rig.subscribe(t, controlToken, control, privIssues), http.StatusOK, "the control's registration")
	_, registered := storedEdgeSessionRecord(t, rig, sessionID)
	_, controlRegistered := storedEdgeSessionRecord(t, rig, control)

	rig.repositories.failWith(http.StatusServiceUnavailable)
	heartbeat := rig.subscribe(t, token, sessionID, pub)
	controlBeat := rig.subscribe(t, controlToken, control, privIssues)
	requireStatus(t, controlBeat, http.StatusOK, "the control's heartbeat during the outage")
	if _, got := storedEdgeSessionRecord(t, rig, control); got <= controlRegistered {
		t.Fatalf("the control's heartbeat during the outage left its entry at revision %d, the registration's %d", got, controlRegistered)
	}
	if entry, got := storedEdgeSessionRecord(t, rig, sessionID); got <= registered {
		t.Errorf("the heartbeat of %s during the repository outage (answered %d %s) left its session entry at revision %d (UpdatedAt %d), the registration's %d: "+
			"the entry ages out at the session bucket's maximum age (%s by default) however long the session keeps beating, and the session is then gone, "+
			"so a send to it is 404 and no agent message reaches it, while a session that follows no GitHub topic is renewed",
			sessionID, heartbeat.Code, heartbeat.Body.String(), got, entry.UpdatedAt, registered, session.BucketMaxAge)
	}

	rig.clock.advance(edgeRepositoryAnswerLife + time.Second)
	rig.storeGithubEvent(t, "acme/pub", "pr.outage")
	agent, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	frames := standIn.collect(t, 1, 10*time.Second)
	if frames[0].item.EventID != agent.EventID {
		t.Fatalf("the session's next frame is %s on %s, want the agent message: a GitHub event was delivered with no fresh repository answer",
			frames[0].item.EventID, frames[0].item.Topic)
	}
	priv := rig.subscribe(t, token, sessionID, pub, "notifications.github.acme.priv.>")
	if row := bucketInterestRow(t, rig.harness.client, sessionID); slices.Contains(row.Topics, "notifications.github.acme.priv.>") {
		t.Fatalf("a registration naming acme/priv during the outage (answered %d %s) stored it: %v", priv.Code, priv.Body.String(), row.Topics)
	}
}

// TestARepositoryOutageRenewsNothingForAnotherKey: a token for a session names projects, and only the
// known-session record says whose key may register the session. Where that record cannot be read either, the
// session's own token renews, so that no agent loses its role to another one in the outage.
func TestARepositoryOutageRenewsNothingForAnotherKey(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                string
		another, unreadable bool
		status              int
		reason              string
		renews              bool
	}{
		{name: "the session's own key", status: http.StatusServiceUnavailable, reason: "repositories_unknown", renews: true},
		{name: "another person's key", another: true, status: http.StatusForbidden},
		{name: "the session's own key, its record unreadable", unreadable: true, status: http.StatusServiceUnavailable, reason: "repositories_unknown", renews: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newEdgeRig(t)
			if !rig.edgeOn() {
				t.Fatal("this row tests an edge listener: ENVOY_EDGE_PROJECTS is set empty")
			}
			const sessionID, pub, role = "ses_edge_outage_key", "notifications.github.acme.pub.>", "legion-priv-priv-1-tester"
			rig.deps.known = openKnownSessionsOn(t, rig.harness.client.Conn, time.Now)
			token := rig.personToken(sessionID, "PRIV")
			requireStatus(t, rig.subscribe(t, token, sessionID, pub), http.StatusOK, "the registration before the outage")
			_, registered := storedEdgeSessionRecord(t, rig, sessionID)
			granted := mustGrantEpochRole(t, rig.deps.registry, sessionID, holdingProcess, role)
			records := keepPresence(t, rig.sessionConsumerRig)
			if row.another {
				rig.caller, token = ciphertokentest.NewCaller(t), "token-of-another-person"
				answer := sessionAnswer(sessionID, "eve@example.com", rig.caller.JKT())
				answer.Projects = []string{"PRIV"}
				rig.broker.Says(token, answer)
			}
			if row.unreadable {
				rig.deps.known = openKnownSessionsOn(t, rig.harness.client.Conn, time.Now, session.WithKnownSessionBucketWrap(withNoLeader))
			}
			rig.repositories.failWith(http.StatusServiceUnavailable)
			var body listenerwire.SubscribeRequest
			if err := json.Unmarshal([]byte(consumerRegistration(sessionID, "epoch-1", pub)), &body); err != nil {
				t.Fatal(err)
			}
			body.ClientInstanceID = holdingProcess

			answer := rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", string(mustJSON(t, body)))

			requireEdgeRefusal(t, answer, row.status, row.reason, "the registration during the outage")
			if _, got := storedEdgeSessionRecord(t, rig, sessionID); (got > registered) != row.renews {
				t.Errorf("the session's entry stands at revision %d, the registration's %d; want it renewed: %t", got, registered, row.renews)
			}
			if after := epochLeaderClaim(t, rig.deps.registry, role); (after.Revision > granted.Revision) != row.renews {
				t.Errorf("%s's claim stands at revision %d, the grant's %d; want it renewed: %t", role, after.Revision, granted.Revision, row.renews)
			}
			records.requireHeld(t, sessionID, "after the registration", map[string]bool{holdingProcess: row.renews})
		})
	}
}
