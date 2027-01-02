//go:build testhooks

package main

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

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
