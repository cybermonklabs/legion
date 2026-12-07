//go:build natslive

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

// TestEdgeSessionBoundHeldHeartbeatChangesNothingOfASessionAnotherCredentialTook holds what an
// edge-forwarded registration does once another credential took its session after the binding
// check: nothing. Token T registered S through replica B, and its heartbeat of S goes through
// replica A, which reaches the hub through a proxy. The proxy lets A's first leader read of S's
// record cross, the heartbeat's binding check, and holds back the next, the heartbeat's reading of
// its binding again before it changes anything (reconfirmEdgeBinding). While it is held an
// in-house registration of S lands on B, following a topic of a project T does not see, and claims
// a role of that project. Once released, T's heartbeat is refused 403 session_not_bound, and S is
// the in-house session's as it left it: its record is at the revision that registration wrote,
// its known-session principal is that registration's, its role claim stands, its interest row and
// consumer filter hold its topic and none the heartbeat asked for, and a frame of its topic reaches
// the in-house client and no connection of T. A heartbeat that acted on its first read alone would
// clear the in-house principal, release that role claim, and write the heartbeat's topic into the
// row and the filter.
func TestEdgeSessionBoundHeldHeartbeatChangesNothingOfASessionAnotherCredentialTook(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_bound_held_heartbeat"
		replicaA  = "example-shared"
		replicaB  = "example-shared-b"
		role      = "legion-rbound-rbound-70-1-reviewer"
	)
	rig := newBoundRig(t, replicaA, replicaB)
	proxy := testnats.StartProxy(t, rig.hub.url)
	a := rig.startShared(t, replicaA, proxy.URL())
	b := rig.startShared(t, replicaB, rig.hub.url)
	token := newEdgeAgentCredential(t, "ada", "tok-held-heartbeat", boundSeen)
	rig.dispatch.live(t, token)
	edgeTopic, heartbeatTopic := issueTopic(boundSeen, boundSeen+"-70"), issueTopic(boundSeen, boundSeen+"-71")
	houseIssue := boundUnseen + "-70"
	houseTopic := issueTopic(boundUnseen, houseIssue)
	rig.mustRegister(t, b, token, sessionID, "epoch-edge", edgeTopic)
	tap := rig.edgeConn(t, token, sessionID)
	plain := rig.tapPlain(t, sessionID)

	held := proxy.WithholdAfter("$JS.API.STREAM.MSG.GET.KV_"+bus.SessionBucket, `"last_by_subj":"$KV.`+bus.SessionBucket+"."+sessionID+`"`, 1)
	heartbeat := rig.registerAsync(t, a, token, sessionID, "epoch-edge", edgeTopic, heartbeatTopic)
	awaitHeld(t, held, "the heartbeat's reading again of "+sessionID+"'s binding through replica A")

	rig.mustRegisterInHouse(t, b, sessionID, "epoch-in-house", houseTopic)
	if status, body := rig.inHouse(t, b, http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, sessionID, role)); status != http.StatusOK {
		t.Fatalf("the in-house role claim of %s was answered %d %s", sessionID, status, body)
	}
	rig.requireUnbound(t, sessionID, "after the in-house registration")
	revision := rig.revisionOf(t, sessionID)
	principal, recorded := rig.knownPrincipalOf(t, sessionID)

	held.Release()
	answer := awaitAnswer(t, heartbeat, "token "+token.id+"'s held heartbeat of "+sessionID)
	requireNotBound(t, answer.status, answer.body, "token "+token.id+"'s heartbeat of "+sessionID+", held past its binding check while an in-house registration took the session")

	if after := rig.revisionOf(t, sessionID); after != revision {
		t.Errorf("the refused heartbeat moved %s's record from the in-house registration's revision %d to %d", sessionID, revision, after)
	}
	if gotPrincipal, gotRecorded := rig.knownPrincipalOf(t, sessionID); gotPrincipal != principal || gotRecorded != recorded {
		t.Errorf("after the refused heartbeat %s's known-session record names principal %q (recorded %v), want the in-house registration's %q (recorded %v)",
			sessionID, gotPrincipal, gotRecorded, principal, recorded)
	}
	roles, err := rig.hub.js.KeyValue(bus.RoleClaimBucket)
	if err != nil {
		t.Fatalf("open the role claim bucket: %v", err)
	}
	claim, err := roles.Get(role)
	if err != nil {
		t.Fatalf("read the claim of %s after the refused heartbeat: %v", role, err)
	}
	var holder struct {
		Session string `json:"holder_session_id"`
	}
	if err := json.Unmarshal(claim.Value(), &holder); err != nil || holder.Session != sessionID {
		t.Errorf("after the refused heartbeat the claim of %s names holder %q (%v), want the in-house session %s", role, holder.Session, err, sessionID)
	}
	if topics := rig.interestTopics(t, sessionID); !slices.Contains(topics, houseTopic) || slices.Contains(topics, heartbeatTopic) {
		t.Errorf("after the refused heartbeat %s's interest row holds %v, want %s and not the heartbeat's %s", sessionID, topics, houseTopic, heartbeatTopic)
	}
	if filter := rig.hub.consumerOf(t, sessionID).Config.FilterSubjects; !slices.Contains(filter, houseTopic) || slices.Contains(filter, heartbeatTopic) {
		t.Errorf("after the refused heartbeat %s's consumer filters on %v, want %s and not the heartbeat's %s", sessionID, filter, houseTopic, heartbeatTopic)
	}
	item := rig.storeComment(t, boundUnseen, houseIssue)
	plain.await(t, "the in-house client of "+sessionID+" after the refused heartbeat", item.EventID)
	requireNone(t, tap, "token "+token.id+"'s connection of "+sessionID+" after the refused heartbeat", item.EventID)
}
