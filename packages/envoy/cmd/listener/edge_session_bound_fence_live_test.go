//go:build natslive

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
)

// boundPrivate is the private project of the held admission's row
// (TestEdgeSessionBoundHeartbeatBesideAnInHouseRegistrationLeavesItsPrivateDelivery): an in-house
// credential's broker token lists it, and no agent token sees it.
const boundPrivate = "SBOUND"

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

// TestEdgeSessionBoundHeartbeatBesideAnInHouseRegistrationLeavesItsPrivateDelivery holds that an
// edge-forwarded request changes nothing of the admission of a session another credential takes
// on the replica both go through. Token T, which sees boundSeen alone, registered S through
// replica B. An in-house registration R of S, whose broker token lists boundPrivate, P, private in
// this deployment and naming R's person, and T's heartbeat H of S both go through replica A, which
// reaches the hub through a proxy. The proxy holds R's consumer write, which carries P's private
// form: R has recorded its admission and holds S's consumer lock. It then lets H's leader reads of
// S's record cross - its binding check, and its reading of the binding again before its
// principal's admission and before its release of refused role claims - and holds the next, before
// H's first pass, once H has passed its admission step. R is released and answered 200, and then
// H is released and refused 403 session_not_bound. S's record names no token, its consumer filters
// on P's private form, and a comment on P's issue that S follows, stored in P's private form,
// reaches S's in-house client. The negative control is an edge request that records its admission
// on the replica as an in-house one does: H then replaces R's admission with T's projects, the
// repair after R's entry write filters S's consumer on that admission, which leaves P's private
// form out, and the relay drops P's comment as one of a project S's admission does not see, so the
// row fails naming the filter and the comment.
func TestEdgeSessionBoundHeartbeatBesideAnInHouseRegistrationLeavesItsPrivateDelivery(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_bound_held_admission"
		replicaA  = "example-shared"
		replicaB  = "example-shared-b"
		person    = "ana@example.com"
	)
	rig := newPrivateBoundRig(t, map[string][]string{boundPrivate: {person}}, replicaA, replicaB)
	proxy := testnats.StartProxy(t, rig.natsURLOf(t, replicaA))
	broker := ciphertokentest.NewStubBroker(t)
	brokerCaller := ciphertokentest.NewCaller(t)
	accountFile := filepath.Join(t.TempDir(), "broker-account-token")
	if err := os.WriteFile(accountFile, []byte(edgeAccountToken), 0o600); err != nil {
		t.Fatalf("write the broker account token: %v", err)
	}
	held := cmdtest.HoldPort(t)
	origin := "http://127.0.0.1:" + strconv.Itoa(held.Port)
	a := rig.startSharedOn(t, held, replicaA, proxy.URL(),
		"ENVOY_AGENT_SECRETS_URL="+broker.Server.URL, "ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="+accountFile, "ENVOY_PUBLIC_URL="+origin)
	b := rig.startShared(t, replicaB, rig.natsURLOf(t, replicaB))
	token := newEdgeAgentCredential(t, "bea", "tok-held-admission", boundSeen)
	rig.dispatch.live(t, token)
	edgeTopic := issueTopic(boundSeen, boundSeen+"-80")
	privateIssue := boundPrivate + "-80"
	houseTopic := issueTopic(boundPrivate, privateIssue)
	rig.mustRegister(t, b, token, sessionID, "epoch-edge", edgeTopic)
	plain := rig.tapPlain(t, sessionID)

	brokerToken := "broker-access-token-of-" + sessionID
	introspection := sessionAnswer(sessionID, person, brokerCaller.JKT())
	introspection.Projects = []string{boundPrivate}
	introspection.ExpiresAt = time.Now().Add(time.Hour).Unix()
	broker.Says(brokerToken, introspection)
	signed := brokerCaller.Signed(t, http.MethodPost, origin+"/v1/interests/subscribe", brokerToken)
	inHouseHeader := http.Header{"Authorization": {signed.Header.Get("Authorization")}, "DPoP": {signed.Header.Get("DPoP")}}

	consumer, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("session %s has no consumer name", sessionID)
	}
	privateForm := contracts.PrivatePrefix + boundPrivate + "."
	consumerWrite := proxy.Withhold("$JS.API.CONSUMER.CREATE."+bus.Stream+"."+consumer, privateForm)
	inHouse := rig.sendAsync(t, a, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-in-house", houseTopic), inHouseHeader)
	awaitHeld(t, consumerWrite, "the in-house registration's consumer write of "+sessionID+", which carries "+boundPrivate+"'s private form, through replica A")

	bindingRead := proxy.WithholdAfter("$JS.API.STREAM.MSG.GET.KV_"+bus.SessionBucket, `"last_by_subj":"$KV.`+bus.SessionBucket+"."+sessionID+`"`, 3)
	heartbeat := rig.registerAsync(t, a, token, sessionID, "epoch-edge", edgeTopic)
	awaitHeld(t, bindingRead, "token "+token.id+"'s heartbeat's reading of "+sessionID+"'s binding before its first pass, through replica A")

	consumerWrite.Release()
	if answer := awaitAnswer(t, inHouse, "the in-house registration of "+sessionID); answer.status != http.StatusOK {
		t.Fatalf("the in-house registration of %s, held at its consumer write while token %s's heartbeat was admitted, was answered %d %s, want 200",
			sessionID, token.id, answer.status, answer.body)
	}
	bindingRead.Release()
	answer := awaitAnswer(t, heartbeat, "token "+token.id+"'s heartbeat of "+sessionID)
	requireNotBound(t, answer.status, answer.body, "token "+token.id+"'s heartbeat of "+sessionID+", admitted while an in-house registration of it was in flight")

	rig.requireUnbound(t, sessionID, "after the in-house registration and the refused heartbeat")
	if filter := rig.hub.consumerOf(t, sessionID).Config.FilterSubjects; !slices.ContainsFunc(filter, func(subject string) bool { return strings.HasPrefix(subject, privateForm) }) {
		t.Errorf("after the refused heartbeat %s's consumer filters on %v, want %s's private form (%s...), which the in-house registration's token lists",
			sessionID, filter, boundPrivate, privateForm)
	}
	item, seq := rig.hub.storeIssueEvent(t, boundPrivate, privateIssue)
	if got, want := rig.hub.storedSubject(t, seq), contracts.PrivateSubject(boundPrivate, item.Topic); got != want {
		t.Fatalf("the stream holds the comment on %s on %s, want its private form %s", privateIssue, got, want)
	}
	plain.await(t, "the in-house client of "+sessionID+", whose registration's token lists "+boundPrivate+", for the comment on "+privateIssue, item.EventID)
}

// TestEdgeSessionBoundRoleClaimLandedAfterAnotherCredentialTookTheSessionIsTakenBack holds a role
// claim's write that lands after another credential took its session: it does not stand. Token T
// registered S through replica B, and an in-house session holds role X of boundSeen, a project T
// sees. T's claim of X for S goes through replica A, which reaches the hub through a proxy that
// holds the claim's write of X's record, after the claim refreshed S's record. While it is held an
// in-house registration of S lands on B. Once released, the claim's write lands over the record it
// read, its check finds S no longer bound to T and writes that record back, and the claim is
// refused 403 session_not_bound: X's claim record is the one the in-house holder's claim wrote,
// byte for byte. The negative control is a claim whose check leaves its write in place: X's record
// then names S, which T no longer holds, and the row fails naming the holder.
func TestEdgeSessionBoundRoleClaimLandedAfterAnotherCredentialTookTheSessionIsTakenBack(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_bound_claim_taken_back"
		holderID  = "ses_bound_claim_holder"
		replicaA  = "example-shared"
		replicaB  = "example-shared-b"
		role      = "legion-pbound-pbound-81-1-reviewer"
	)
	rig := newBoundRig(t, replicaA, replicaB)
	proxy := testnats.StartProxy(t, rig.hub.url)
	a := rig.startShared(t, replicaA, proxy.URL())
	b := rig.startShared(t, replicaB, rig.hub.url)
	token := newEdgeAgentCredential(t, "ada", "tok-claim-taken-back", boundSeen)
	rig.dispatch.live(t, token)
	rig.mustRegister(t, b, token, sessionID, "epoch-edge", issueTopic(boundSeen, boundSeen+"-81"))
	rig.mustRegisterInHouse(t, b, holderID, "epoch-holder", issueTopic(boundSeen, boundSeen+"-82"))
	claimBody := func(sessionID string) string { return fmt.Sprintf(`{"session_id":%q,"role":%q}`, sessionID, role) }
	if status, body := rig.inHouse(t, b, http.MethodPost, "/v1/roles/set", claimBody(holderID)); status != http.StatusOK {
		t.Fatalf("the in-house claim of %s by %s was answered %d %s", role, holderID, status, body)
	}
	roles, err := rig.hub.js.KeyValue(bus.RoleClaimBucket)
	if err != nil {
		t.Fatalf("open the role claim bucket: %v", err)
	}
	before, err := roles.Get(role)
	if err != nil {
		t.Fatalf("read the claim of %s before token %s's claim: %v", role, token.id, err)
	}

	claimWrite := proxy.Withhold("$KV."+bus.RoleClaimBucket+"."+role, "")
	claim := rig.sendAsync(t, a, http.MethodPost, "/v1/roles/set", claimBody(sessionID), rig.forwarded(token))
	awaitHeld(t, claimWrite, "token "+token.id+"'s write of "+role+"'s claim for "+sessionID+" through replica A")
	rig.mustRegisterInHouse(t, b, sessionID, "epoch-in-house", issueTopic(boundUnseen, boundUnseen+"-81"))
	rig.requireUnbound(t, sessionID, "after the in-house registration")

	claimWrite.Release()
	answer := awaitAnswer(t, claim, "token "+token.id+"'s claim of "+role+" for "+sessionID)
	requireNotBound(t, answer.status, answer.body, "token "+token.id+"'s claim of "+role+" for "+sessionID+", whose write landed after an in-house registration took the session")
	after, err := roles.Get(role)
	if err != nil {
		t.Fatalf("read the claim of %s after token %s's refused claim: %v", role, token.id, err)
	}
	if !bytes.Equal(after.Value(), before.Value()) {
		var holder struct {
			Session string `json:"holder_session_id"`
		}
		_ = json.Unmarshal(after.Value(), &holder)
		t.Errorf("after token %s's refused claim the claim of %s names holder %q and reads %s, want the in-house holder %s's claim as it stood: %s",
			token.id, role, holder.Session, after.Value(), holderID, before.Value())
	}
}

// TestEdgeSessionBoundDeregistrationLandedAfterAnotherCredentialTookTheSessionIsTakenBack holds an
// unsubscribe's interest row write that lands after another credential took its session: it does
// not stand. Token T registered S through replica B. T's deregistration of S, which names no topic
// and so removes the whole interest row, goes through replica A, which reaches the hub through a
// proxy that holds the deregistration's write of S's row. While it is held an in-house
// registration of S lands on B, following a topic of boundUnseen, and writes S's row. Once
// released, the deregistration's write is refused the revision it read, its next attempt writes
// over the in-house row, its check finds S no longer bound to T and writes that row back, and it is
// refused 403 session_not_bound: S's row holds the in-house topic, and S's consumer filters on it.
// The negative control is a removal whose check leaves its write in place: S's row is then left
// with no topic and its consumer with its own agent subject alone, and the row fails naming both.
func TestEdgeSessionBoundDeregistrationLandedAfterAnotherCredentialTookTheSessionIsTakenBack(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_bound_deregistration_taken_back"
		replicaA  = "example-shared"
		replicaB  = "example-shared-b"
	)
	rig := newBoundRig(t, replicaA, replicaB)
	proxy := testnats.StartProxy(t, rig.hub.url)
	a := rig.startShared(t, replicaA, proxy.URL())
	b := rig.startShared(t, replicaB, rig.hub.url)
	token := newEdgeAgentCredential(t, "ada", "tok-deregistration-taken-back", boundSeen)
	rig.dispatch.live(t, token)
	houseTopic := issueTopic(boundUnseen, boundUnseen+"-83")
	rig.mustRegister(t, b, token, sessionID, "epoch-edge", issueTopic(boundSeen, boundSeen+"-83"))

	rowWrite := proxy.Withhold("$KV."+bus.InterestBucket+"."+sessionID, "")
	deregistration := rig.sendAsync(t, a, http.MethodPost, "/v1/interests/unsubscribe", fmt.Sprintf(`{"session_id":%q}`, sessionID), rig.forwarded(token))
	awaitHeld(t, rowWrite, "token "+token.id+"'s deregistration's write of "+sessionID+"'s interest row through replica A")
	rig.mustRegisterInHouse(t, b, sessionID, "epoch-in-house", houseTopic)
	rig.requireUnbound(t, sessionID, "after the in-house registration")

	rowWrite.Release()
	answer := awaitAnswer(t, deregistration, "token "+token.id+"'s deregistration of "+sessionID)
	requireNotBound(t, answer.status, answer.body, "token "+token.id+"'s deregistration of "+sessionID+", whose write landed after an in-house registration took the session")
	if topics := rig.interestTopics(t, sessionID); !slices.Contains(topics, houseTopic) {
		t.Errorf("after token %s's refused deregistration %s's interest row holds %v, want the in-house registration's %s", token.id, sessionID, topics, houseTopic)
	}
	if filter := rig.hub.consumerOf(t, sessionID).Config.FilterSubjects; !slices.Contains(filter, houseTopic) {
		t.Errorf("after token %s's refused deregistration %s's consumer filters on %v, want the in-house registration's %s", token.id, sessionID, filter, houseTopic)
	}
}

// TestEdgeSessionBoundHeartbeatRowWrittenBeforeAnotherCredentialTookTheSessionIsTakenBack holds a
// registration's interest row that lands between another credential's row and its record: it does
// not stand. Token T registered S through replica B. An in-house registration R of S, following a
// topic of boundUnseen, which T does not see, goes through B and T's heartbeat H through replica A,
// each reaching the hub through one proxy, which holds each one's write of S's record. R has
// written its row, and H, which read that row and whose readings of its binding all found S still
// bound to T, has written its own over it, without R's topic, which its hold drops. R's record
// write is released and R is answered 200, its repair filtering S's consumer on the row H wrote;
// then H's, which is refused the binding R ended, and H is refused 403 session_not_bound. H takes
// its row write back before its settle, so S's row holds R's topic and not H's, and S's consumer
// filters on R's topic. The negative control is a registration that leaves its row write in place:
// S's row is then H's, and its consumer filters on it, and the row fails naming both.
func TestEdgeSessionBoundHeartbeatRowWrittenBeforeAnotherCredentialTookTheSessionIsTakenBack(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_bound_row_taken_back"
		replicaA  = "example-shared"
		replicaB  = "example-shared-b"
	)
	rig := newBoundRig(t, replicaA, replicaB)
	proxy := testnats.StartProxy(t, rig.hub.url)
	a := rig.startShared(t, replicaA, proxy.URL())
	b := rig.startShared(t, replicaB, proxy.URL())
	token := newEdgeAgentCredential(t, "ada", "tok-row-taken-back", boundSeen)
	rig.dispatch.live(t, token)
	edgeTopic, heartbeatTopic := issueTopic(boundSeen, boundSeen+"-84"), issueTopic(boundSeen, boundSeen+"-85")
	houseTopic := issueTopic(boundUnseen, boundUnseen+"-84")
	rig.mustRegister(t, b, token, sessionID, "epoch-edge", edgeTopic)

	recordSubject := "$KV." + bus.SessionBucket + "." + sessionID
	houseRecord := proxy.Withhold(recordSubject, `"epoch-in-house"`)
	inHouse := rig.sendAsync(t, b, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-in-house", houseTopic), bearer(listenerTestToken))
	awaitHeld(t, houseRecord, "the in-house registration's write of "+sessionID+"'s record through replica B")
	heartbeatRecord := proxy.Withhold(recordSubject, `"epoch-edge"`)
	heartbeat := rig.registerAsync(t, a, token, sessionID, "epoch-edge", edgeTopic, heartbeatTopic)
	awaitHeld(t, heartbeatRecord, "token "+token.id+"'s heartbeat's write of "+sessionID+"'s record through replica A")
	if topics := rig.interestTopics(t, sessionID); slices.Contains(topics, houseTopic) || !slices.Contains(topics, heartbeatTopic) {
		t.Fatalf("with both record writes held %s's interest row holds %v, want the heartbeat's row, with %s and without the in-house %s", sessionID, topics, heartbeatTopic, houseTopic)
	}

	houseRecord.Release()
	if answer := awaitAnswer(t, inHouse, "the in-house registration of "+sessionID); answer.status != http.StatusOK {
		t.Fatalf("the in-house registration of %s, held at its record write, was answered %d %s, want 200", sessionID, answer.status, answer.body)
	}
	rig.requireUnbound(t, sessionID, "after the in-house registration")
	heartbeatRecord.Release()
	answer := awaitAnswer(t, heartbeat, "token "+token.id+"'s heartbeat of "+sessionID)
	requireNotBound(t, answer.status, answer.body, "token "+token.id+"'s heartbeat of "+sessionID+", whose row landed before an in-house registration took the session")
	if topics := rig.interestTopics(t, sessionID); !slices.Contains(topics, houseTopic) || slices.Contains(topics, heartbeatTopic) {
		t.Errorf("after token %s's refused heartbeat %s's interest row holds %v, want the in-house registration's %s and not the heartbeat's %s", token.id, sessionID, topics, houseTopic, heartbeatTopic)
	}
	if filter := rig.hub.consumerOf(t, sessionID).Config.FilterSubjects; !slices.Contains(filter, houseTopic) || slices.Contains(filter, heartbeatTopic) {
		t.Errorf("after token %s's refused heartbeat %s's consumer filters on %v, want the in-house registration's %s and not the heartbeat's %s", token.id, sessionID, filter, houseTopic, heartbeatTopic)
	}
}
