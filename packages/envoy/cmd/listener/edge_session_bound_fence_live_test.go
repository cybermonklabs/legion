//go:build natslive

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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
// unsubscribe's interest-row write after another credential takes its session, and a relay restart
// that reads that write but acts only after the unsubscribe is refused. Token T registered S
// through B. A holds T's deregistration write while an in-house registration on B takes S and
// follows houseTopic. The deregistration retries over that row. B's relay restart reads the empty
// provisional row, but receives that read only after A takes its write back, refollows the restored
// row and answers 403. B can then briefly replace A's filter with the agent subjects alone.
// Its fence re-reads the row, sees the take-back's higher revision and corrects the filter before
// the restart opens its new pull. The row waits for those passes, not merely A's response.
// A message stored while B's fence is held must reach the in-house client after that correction;
// the restart has no active pull to pass over it while the filter is narrowed.
func TestEdgeSessionBoundDeregistrationLandedAfterAnotherCredentialTookTheSessionIsTakenBack(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_bound_deregistration_taken_back"
		replicaA  = "example-shared"
		replicaB  = "example-shared-b"
	)
	rig := newBoundRig(t, replicaA, replicaB)
	proxy := testnats.StartProxy(t, rig.hub.url)
	proxyB := testnats.StartProxy(t, rig.hub.url)
	a := rig.startShared(t, replicaA, proxy.URL())
	b := rig.startShared(t, replicaB, proxyB.URL())
	token := newEdgeAgentCredential(t, "ada", "tok-deregistration-taken-back", boundSeen)
	rig.dispatch.live(t, token)
	houseTopic := issueTopic(boundUnseen, boundUnseen+"-83")
	edgeIssue := boundSeen + "-83"
	rig.mustRegister(t, b, token, sessionID, "epoch-edge", issueTopic(boundSeen, edgeIssue))
	tap := rig.edgeConn(t, token, sessionID)
	initial := rig.storeComment(t, boundSeen, edgeIssue)
	tap.await(t, "B's initial relay of "+sessionID+" before its in-house registration", initial.EventID)
	plain := rig.tapPlain(t, sessionID)

	rowSubject := "$KV." + bus.InterestBucket + "." + sessionID
	rowReadSubject := "$JS.API.DIRECT.GET.KV_" + bus.InterestBucket + "." + rowSubject
	rowWrite := proxy.Withhold(rowSubject, "")
	deregistration := rig.sendAsync(t, a, http.MethodPost, "/v1/interests/unsubscribe", fmt.Sprintf(`{"session_id":%q}`, sessionID), rig.forwarded(token))
	awaitHeld(t, rowWrite, "token "+token.id+"'s deregistration's write of "+sessionID+"'s interest row through replica A")
	// B's registration reads the row for its planned write, its confirmation and that
	// confirmation's fence. Hold the relay restart's following read until the provisional write.
	restartRead := proxyB.WithholdAfter(rowReadSubject, "", 3)
	restartAnswer := proxyB.WithholdReplyAfter(rowReadSubject, "", 3)
	t.Cleanup(restartRead.Release)
	t.Cleanup(restartAnswer.Release)
	rig.mustRegisterInHouse(t, b, sessionID, "epoch-in-house", houseTopic)
	rig.requireUnbound(t, sessionID, "after the in-house registration")
	awaitHeld(t, restartRead, "B's relay restart's read of "+sessionID+"'s interest row")

	rowAnswer := proxy.WithholdReply(rowSubject, "")
	t.Cleanup(rowAnswer.Release)
	rowWrite.Release()
	awaitHeld(t, rowAnswer, "the deregistration's provisional write over the in-house row")
	restartRead.Release()
	awaitHeld(t, restartAnswer, "B's relay restart's answer carrying the provisional row")
	// B's next row read is its fence, after it has made its consumer call. Hold it so B's filter
	// stays narrowed until the message below is stored.
	fenceRead := proxyB.Withhold(rowReadSubject, "")
	t.Cleanup(fenceRead.Release)
	rowAnswer.Release()
	answer := awaitAnswer(t, deregistration, "token "+token.id+"'s deregistration of "+sessionID)
	requireNotBound(t, answer.status, answer.body, "token "+token.id+"'s deregistration of "+sessionID+", whose write landed after an in-house registration took the session")
	if topics := rig.interestTopics(t, sessionID); !slices.Contains(topics, houseTopic) {
		t.Errorf("after token %s's refused deregistration %s's interest row holds %v, want the in-house registration's %s", token.id, sessionID, topics, houseTopic)
	}
	// B's restart waits on its held answer, so the filter here is the one A's refusal left.
	if filter := rig.hub.consumerOf(t, sessionID).Config.FilterSubjects; !slices.Contains(filter, houseTopic) {
		t.Errorf("after token %s's refused deregistration %s's consumer filters on %v, want the in-house registration's %s", token.id, sessionID, filter, houseTopic)
	}
	restartAnswer.Release()
	awaitHeld(t, fenceRead, "B's fence after its delayed restart of "+sessionID+"'s consumer")
	duringRestart := rig.storeComment(t, boundUnseen, boundUnseen+"-83")
	fenceRead.Release()
	testwait.Until(t, "B's restart fence to restore "+sessionID+"'s in-house topic", func() ([]string, bool) {
		filter := rig.hub.consumerOf(t, sessionID).Config.FilterSubjects
		return filter, slices.Contains(filter, houseTopic)
	})
	plain.await(t, "the in-house message stored while B's filter fence was held", duringRestart.EventID)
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

// TestEdgeSessionBoundRoleClaimWhoseAnswerWasLostAfterAnotherCredentialTookTheSessionIsTakenBack
// holds a role claim whose write lands and whose answer is lost: it does not stand once another
// credential took its session. Token T registered S through replica B, and an in-house session
// holds role X of boundSeen, a project T sees. T's claim of X for S goes through replica A, which
// reaches the hub through a proxy that lets the claim's write of X's record cross and holds back the
// hub's answer to it. While it is held an in-house registration of S lands on B. The claim's tries
// end with no answer, and the leader read identifies this call's landed claim by S and its own
// grant id: it is checked as a write that landed, its check finds S no longer bound to T
// and writes the record it replaced back, and the claim is refused 403 session_not_bound: X's claim
// record is the one the in-house holder's claim wrote, byte for byte. The negative control is a
// claim whose lost answer skips the check: it is answered the write's own failure, X's record then
// names S, which T no longer holds, and the row fails naming the answer and the holder.
func TestEdgeSessionBoundRoleClaimWhoseAnswerWasLostAfterAnotherCredentialTookTheSessionIsTakenBack(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_bound_claim_answer_lost"
		holderID  = "ses_bound_claim_answer_holder"
		replicaA  = "example-shared"
		replicaB  = "example-shared-b"
		role      = "legion-pbound-pbound-86-1-reviewer"
	)
	rig := newBoundRig(t, replicaA, replicaB)
	proxy := testnats.StartProxy(t, rig.hub.url)
	a := rig.startShared(t, replicaA, proxy.URL())
	b := rig.startShared(t, replicaB, rig.hub.url)
	token := newEdgeAgentCredential(t, "ada", "tok-claim-answer-lost", boundSeen)
	rig.dispatch.live(t, token)
	rig.mustRegister(t, b, token, sessionID, "epoch-edge", issueTopic(boundSeen, boundSeen+"-86"))
	rig.mustRegisterInHouse(t, b, holderID, "epoch-holder", issueTopic(boundSeen, boundSeen+"-87"))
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

	// The claim's record names S, which the in-house holder's does not, so the proxy holds the
	// answer to the claim's write alone.
	claimAnswer := proxy.WithholdReply("$KV."+bus.RoleClaimBucket+"."+role, sessionID)
	claim := rig.sendAsync(t, a, http.MethodPost, "/v1/roles/set", claimBody(sessionID), rig.forwarded(token))
	awaitHeld(t, claimAnswer, "the hub's answer to token "+token.id+"'s write of "+role+"'s claim for "+sessionID+" through replica A")
	rig.mustRegisterInHouse(t, b, sessionID, "epoch-in-house", issueTopic(boundUnseen, boundUnseen+"-86"))
	rig.requireUnbound(t, sessionID, "after the in-house registration")

	answer := awaitAnswer(t, claim, "token "+token.id+"'s claim of "+role+" for "+sessionID)
	requireNotBound(t, answer.status, answer.body, "token "+token.id+"'s claim of "+role+" for "+sessionID+", whose write landed and whose answer was lost while an in-house registration took the session")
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

// laggingClaimBucket answers direct gets of role with the earlier holder's entry, while leader
// reads reach the real bucket. Its first update naming claimant lands but waits on lostAnswer
// before answering a timeout. The test takes the session with another credential during that wait.
// Every other write, including the claim's undo, reaches the bucket unchanged.
type laggingClaimBucket struct {
	natsgo.KeyValue
	role       string
	claimant   string
	earlier    natsgo.KeyValueEntry
	lost       atomic.Bool
	written    chan landedClaimAnswer
	lostAnswer <-chan struct{}
}

type landedClaimAnswer struct {
	revision uint64
	err      error
}

func (kv *laggingClaimBucket) Get(key string) (natsgo.KeyValueEntry, error) {
	if key == kv.role {
		return kv.earlier, nil
	}
	return kv.KeyValue.Get(key)
}

func (kv *laggingClaimBucket) Update(key string, value []byte, last uint64) (uint64, error) {
	claim, decodeErr := store.DecodeRoleClaim(value)
	if key != kv.role || decodeErr != nil || claim.HolderSessionID != kv.claimant || !kv.lost.CompareAndSwap(false, true) {
		return kv.KeyValue.Update(key, value, last)
	}
	revision, err := kv.KeyValue.Update(key, value, last)
	kv.written <- landedClaimAnswer{revision: revision, err: err}
	<-kv.lostAnswer
	return 0, natsgo.ErrTimeout
}

// A lost-answer role claim is checked against the leader's record even when a direct get answers
// the claim it replaced. The live in-process relay rig lets the role bucket's handle model a
// lagging replica without changing the production read path: T's claim of X for S lands, its answer
// is lost, and an in-house registration takes S before recovery. Direct gets still name X's earlier
// holder H; the leader holds T's grant. Recovery checks that grant, takes it back at the leader's
// revision, and answers 403 session_not_bound. H keeps X, and X's next message reaches H, not S.
// Control: replace landedOwnWrite's leader read with a direct get; the check is skipped and T's
// claim stands, so the refusal and the stored-claim assertions fail.
func TestEdgeSessionBoundRoleClaimWhoseAnswerWasLostIsTakenBackThoughADirectGetAnswersTheEarlierHolder(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_bound_claim_lagging_copy"
		holderID  = "ses_bound_claim_lagging_holder"
		role      = "legion-priv-priv-93-reviewer"
	)
	rig := newScopeRig(t)
	token := rig.credential(t, relaySocketPerson)
	rig.register(t, token, sessionID, "epoch-edge")
	rig.owner.post(t, "/v1/interests/subscribe", consumerRegistration(holderID, "epoch-holder"))
	claimBody := func(sessionID string) string { return fmt.Sprintf(`{"session_id":%q,"role":%q}`, sessionID, role) }
	rig.owner.post(t, "/v1/roles/set", claimBody(holderID))

	lostAnswer := make(chan struct{})
	release := sync.OnceFunc(func() { close(lostAnswer) })
	t.Cleanup(release)
	var lagging *laggingClaimBucket
	var base bus.KeyValue
	swapRegistryRoleHandle(t, rig.owner.deps.registry, func(original bus.KeyValue) bus.KeyValue {
		base = original
		earlier, err := base.Get(role)
		if err != nil {
			t.Fatalf("read the earlier holder's claim: %v", err)
		}
		lagging = &laggingClaimBucket{
			KeyValue: base.Legacy(), role: role, claimant: sessionID, earlier: earlier,
			written: make(chan landedClaimAnswer, 1), lostAnswer: lostAnswer,
		}
		return bus.NewKeyValue(lagging, base.WatchHandle(), base.Streams())
	})
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.call(t, token, http.MethodPost, "/v1/roles/set", claimBody(sessionID)) }()
	written := testwait.Receive(t, "T's claim to land before its answer is lost", lagging.written)
	if written.err != nil || written.revision == 0 {
		t.Fatalf("T's claim write answered revision %d, %v, want a write that landed", written.revision, written.err)
	}
	leader, err := base.ReadFromLeader(testwait.Context(t), role)
	if err != nil || leader.Revision != written.revision {
		t.Fatalf("read T's landed claim from the leader: %+v, %v; want revision %d", leader, err, written.revision)
	}
	claim, err := store.DecodeRoleClaim(leader.Value)
	if err != nil || claim.HolderSessionID != sessionID || claim.GrantID == "" {
		t.Fatalf("the leader holds %s (%v), want T's claim naming S under its grant id", leader.Value, err)
	}
	copied, err := lagging.Get(role)
	if err != nil || copied.Revision() != lagging.earlier.Revision() || !bytes.Equal(copied.Value(), lagging.earlier.Value()) {
		t.Fatalf("the lagging direct get answered %v, %v, want H's earlier claim", copied, err)
	}
	rig.owner.post(t, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-in-house"))
	entry, err := rig.owner.deps.sessions.RefreshFromLeader(testwait.Context(t), sessionID)
	if err != nil || entry.Edge != nil {
		t.Fatalf("S's record after the in-house registration is %+v, %v; want no agent-token binding", entry, err)
	}
	release()
	answer := testwait.Receive(t, "T's claim's lost-answer recovery", answered)
	after, err := base.ReadFromLeader(testwait.Context(t), role)
	if err != nil {
		t.Fatalf("read X's claim after recovery: %v", err)
	}
	if !bytes.Equal(after.Value, lagging.earlier.Value()) {
		t.Errorf("after recovery X's claim is %s, want H's claim as it stood: %s", after.Value, lagging.earlier.Value())
	}
	requireNotBound(t, answer.Code, answer.Body.String(), "T's claim recovered from a leader whose copy still names H")
	// Stop modelling the stale copy so the publish resolves the record recovery really left.
	swapRegistryRoleHandle(t, rig.owner.deps.registry, func(bus.KeyValue) bus.KeyValue { return base })
	holder := startSessionStandIn(t, rig.owner.url, holderID, answerDone)
	session := startSessionStandIn(t, rig.owner.url, sessionID, answerDone)
	publishInHouseRole(t, rig, role)
	subject := contracts.RoleSubject(relaySocketProject, role)
	testwait.Until(t, "H to receive X's next message", func() (string, bool) {
		frame := testwait.Receive(t, "the earlier holder's next frame", holder.frames)
		return frame.item.Topic, frame.item.Topic == subject
	})
	rig.owner.noneThroughMarker(t, session, sessionID)
}

// TestEdgeSessionBoundDeregistrationWhoseAnswerWasLostAfterAnotherCredentialTookTheSessionIsTakenBack
// holds an unsubscribe's interest row write that lands and whose answer is lost: it does not stand
// once another credential took its session. Token T registered S through replica B. T's
// deregistration of S, which names no topic and so removes the whole interest row, goes through
// replica A, which reaches the hub through a proxy that holds the deregistration's write of S's row.
// While it is held an in-house registration of S lands on B, following a topic of boundUnseen, and
// writes S's row. Once released, the deregistration's write is refused the revision it read, and its
// next attempt, which writes over the in-house row, crosses while the proxy holds back the hub's
// answer to it. The write's tries end with no answer, and its read of S's row at the stream's
// leader finds the row it wrote, so it is checked as a write that landed: the check finds S no
// longer bound to T and writes the in-house row back, and the deregistration is refused 403
// session_not_bound: S's row holds the in-house topic, and S's consumer filters on it. The negative
// control is a write whose lost answer is never read again: the deregistration is then answered
// the write's own failure and leaves S's row with no topic, and the row fails naming both.
func TestEdgeSessionBoundDeregistrationWhoseAnswerWasLostAfterAnotherCredentialTookTheSessionIsTakenBack(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_bound_deregistration_answer_lost"
		replicaA  = "example-shared"
		replicaB  = "example-shared-b"
	)
	rig := newBoundRig(t, replicaA, replicaB)
	proxy := testnats.StartProxy(t, rig.hub.url)
	a := rig.startShared(t, replicaA, proxy.URL())
	b := rig.startShared(t, replicaB, rig.hub.url)
	token := newEdgeAgentCredential(t, "ada", "tok-deregistration-answer-lost", boundSeen)
	rig.dispatch.live(t, token)
	houseTopic := issueTopic(boundUnseen, boundUnseen+"-88")
	rig.mustRegister(t, b, token, sessionID, "epoch-edge", issueTopic(boundSeen, boundSeen+"-88"))

	rowSubject := "$KV." + bus.InterestBucket + "." + sessionID
	rowWrite := proxy.Withhold(rowSubject, "")
	deregistration := rig.sendAsync(t, a, http.MethodPost, "/v1/interests/unsubscribe", fmt.Sprintf(`{"session_id":%q}`, sessionID), rig.forwarded(token))
	awaitHeld(t, rowWrite, "token "+token.id+"'s deregistration's write of "+sessionID+"'s interest row through replica A")
	rig.mustRegisterInHouse(t, b, sessionID, "epoch-in-house", houseTopic)
	rig.requireUnbound(t, sessionID, "after the in-house registration")

	// The write the release sends on was read before this hold, which judges the deregistration's
	// next write of the row alone: the one over the in-house row, which holds no topic. The write
	// that takes it back holds the in-house topic, and its answer crosses.
	rowAnswer := proxy.WithholdReply(rowSubject, `"topics":null`)
	rowWrite.Release()
	awaitHeld(t, rowAnswer, "the hub's answer to token "+token.id+"'s deregistration's write of "+sessionID+"'s interest row over the in-house row")
	answer := awaitAnswer(t, deregistration, "token "+token.id+"'s deregistration of "+sessionID)
	requireNotBound(t, answer.status, answer.body, "token "+token.id+"'s deregistration of "+sessionID+", whose write over the in-house row landed and whose answer was lost")
	if topics := rig.interestTopics(t, sessionID); !slices.Contains(topics, houseTopic) {
		t.Errorf("after token %s's refused deregistration %s's interest row holds %v, want the in-house registration's %s", token.id, sessionID, topics, houseTopic)
	}
	if filter := rig.hub.consumerOf(t, sessionID).Config.FilterSubjects; !slices.Contains(filter, houseTopic) {
		t.Errorf("after token %s's refused deregistration %s's consumer filters on %v, want the in-house registration's %s", token.id, sessionID, filter, houseTopic)
	}
}

// TestEdgeSessionBoundHeartbeatRowWhoseAnswerWasLostBeforeAnotherCredentialTookTheSessionIsTakenBack
// holds a registration's interest row that lands, and whose answer is lost, between another
// credential's row and its record: it does not stand. Token T registered S through replica B. An
// in-house registration R of S, following a topic of boundUnseen, which T does not see, goes through
// B and T's heartbeat H through replica A, each reaching the hub through one proxy, which holds R's
// write of S's record and lets H's write of S's row cross while it holds back the hub's answer to it:
// H, which read R's row and whose readings of its binding all found S still bound to T, has written
// its own over it, without R's topic, which its hold drops. R's record write is released and R is
// answered 200. H's write's tries end with no answer, and its read of S's row at the stream's leader
// finds the row it wrote, so it goes on as a write that landed: its record write is refused the
// binding R ended, H takes its row write back before its settle and is refused 403
// session_not_bound. S's row holds R's topic and not H's, and S's consumer filters on R's topic.
// The negative control is a write whose lost answer is never read again: H is then answered the
// write's own failure, S's row is H's and its consumer filters on it, and the row fails naming all
// three.
func TestEdgeSessionBoundHeartbeatRowWhoseAnswerWasLostBeforeAnotherCredentialTookTheSessionIsTakenBack(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_bound_row_answer_lost"
		replicaA  = "example-shared"
		replicaB  = "example-shared-b"
	)
	rig := newBoundRig(t, replicaA, replicaB)
	proxy := testnats.StartProxy(t, rig.hub.url)
	a := rig.startShared(t, replicaA, proxy.URL())
	b := rig.startShared(t, replicaB, proxy.URL())
	token := newEdgeAgentCredential(t, "ada", "tok-row-answer-lost", boundSeen)
	rig.dispatch.live(t, token)
	edgeTopic, heartbeatTopic := issueTopic(boundSeen, boundSeen+"-89"), issueTopic(boundSeen, boundSeen+"-90")
	houseTopic := issueTopic(boundUnseen, boundUnseen+"-89")
	rig.mustRegister(t, b, token, sessionID, "epoch-edge", edgeTopic)

	houseRecord := proxy.Withhold("$KV."+bus.SessionBucket+"."+sessionID, `"epoch-in-house"`)
	inHouse := rig.sendAsync(t, b, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-in-house", houseTopic), bearer(listenerTestToken))
	awaitHeld(t, houseRecord, "the in-house registration's write of "+sessionID+"'s record through replica B")
	// The heartbeat's row alone follows heartbeatTopic, matched up to its last token: the row's JSON
	// spells ">" as "\u003e".
	rowAnswer := proxy.WithholdReply("$KV."+bus.InterestBucket+"."+sessionID, strings.TrimSuffix(heartbeatTopic, ">"))
	heartbeat := rig.registerAsync(t, a, token, sessionID, "epoch-edge", edgeTopic, heartbeatTopic)
	awaitHeld(t, rowAnswer, "the hub's answer to token "+token.id+"'s heartbeat's write of "+sessionID+"'s interest row through replica A")
	if topics := rig.interestTopics(t, sessionID); slices.Contains(topics, houseTopic) || !slices.Contains(topics, heartbeatTopic) {
		t.Fatalf("with the heartbeat's row answer held %s's interest row holds %v, want the heartbeat's row, with %s and without the in-house %s", sessionID, topics, heartbeatTopic, houseTopic)
	}

	houseRecord.Release()
	if answer := awaitAnswer(t, inHouse, "the in-house registration of "+sessionID); answer.status != http.StatusOK {
		t.Fatalf("the in-house registration of %s, held at its record write, was answered %d %s, want 200", sessionID, answer.status, answer.body)
	}
	rig.requireUnbound(t, sessionID, "after the in-house registration")
	answer := awaitAnswer(t, heartbeat, "token "+token.id+"'s heartbeat of "+sessionID)
	requireNotBound(t, answer.status, answer.body, "token "+token.id+"'s heartbeat of "+sessionID+", whose row landed before an in-house registration took the session and whose answer was lost")
	if topics := rig.interestTopics(t, sessionID); !slices.Contains(topics, houseTopic) || slices.Contains(topics, heartbeatTopic) {
		t.Errorf("after token %s's refused heartbeat %s's interest row holds %v, want the in-house registration's %s and not the heartbeat's %s", token.id, sessionID, topics, houseTopic, heartbeatTopic)
	}
	if filter := rig.hub.consumerOf(t, sessionID).Config.FilterSubjects; !slices.Contains(filter, houseTopic) || slices.Contains(filter, heartbeatTopic) {
		t.Errorf("after token %s's refused heartbeat %s's consumer filters on %v, want the in-house registration's %s and not the heartbeat's %s", token.id, sessionID, filter, houseTopic, heartbeatTopic)
	}
}

// TestEdgeSessionBoundRefusedHeartbeatSettlesOnTheRecordItsRefusalRead holds that the settle of a
// refused edge heartbeat builds the consumer filter of a session another credential took from that
// credential's record, and not from a copy of the session bucket that still holds the token's.
// Token T, which sees boundSeen alone, registered S through replica B. Replica A reaches the hub
// through a proxy, and its copy holds T's record: an in-house read of S through A answers it. The
// proxy then holds back the hub's deliveries of S's record to A, and T's heartbeat H of S, which
// follows one topic more, goes through A and is held at its consumer write. An in-house registration
// R of S, on the same epoch, whose broker token lists boundPrivate, P, private in this deployment and
// naming R's person, goes through B and is answered 200, while A's copy has not applied R's record.
// H's consumer write is released, H's reading of its binding again finds S taken and refuses it 403
// session_not_bound, and its settle builds S's filter from S's record as A's copy holds it: R's,
// which that leader read applied to the copy. So S's consumer filters on a subject that holds P's
// private form of R's topic, and a comment on P's issue, stored in its private form, reaches S's
// in-house client. The negative control is a refusal that leaves A's copy to its watcher: the settle
// then builds S's filter from T's record, whose projects hold no private one, and the row fails
// naming the filter and the comment.
func TestEdgeSessionBoundRefusedHeartbeatSettlesOnTheRecordItsRefusalRead(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_bound_stale_copy"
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
	a := rig.startShared(t, replicaA, proxy.URL())
	b := rig.startSharedOn(t, held, replicaB, rig.natsURLOf(t, replicaB),
		"ENVOY_AGENT_SECRETS_URL="+broker.Server.URL, "ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="+accountFile, "ENVOY_PUBLIC_URL="+origin)
	token := newEdgeAgentCredential(t, "bea", "tok-stale-copy", boundSeen)
	rig.dispatch.live(t, token)
	edgeTopic, heartbeatTopic := issueTopic(boundSeen, boundSeen+"-91"), issueTopic(boundSeen, boundSeen+"-92")
	privateIssue := boundPrivate + "-91"
	houseTopic := issueTopic(boundPrivate, privateIssue)
	rig.mustRegister(t, b, token, sessionID, "epoch-edge", edgeTopic)
	plain := rig.tapPlain(t, sessionID)
	// The read answers from A's copy, or reads the bucket into it on a miss, so A's copy holds T's
	// record from here on.
	if status, body := rig.inHouse(t, a, http.MethodGet, "/v1/registry/"+sessionID, ""); status != http.StatusOK {
		t.Fatalf("the in-house read of %s through replica A was answered %d %s, want 200", sessionID, status, body)
	}

	deliveries := proxy.WithholdDeliveries("$KV." + bus.SessionBucket + "." + sessionID)
	consumer, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("session %s has no consumer name", sessionID)
	}
	// The heartbeat's filter alone holds heartbeatTopic, matched up to its last token: the request's
	// JSON spells ">" as "\u003e".
	heartbeatFilter := proxy.Withhold("$JS.API.CONSUMER.CREATE."+bus.Stream+"."+consumer, strings.TrimSuffix(heartbeatTopic, ">"))
	heartbeat := rig.registerAsync(t, a, token, sessionID, "epoch-edge", edgeTopic, heartbeatTopic)
	awaitHeld(t, heartbeatFilter, "token "+token.id+"'s heartbeat's consumer write of "+sessionID+", which follows "+heartbeatTopic+", through replica A")

	brokerToken := "broker-access-token-of-" + sessionID
	introspection := sessionAnswer(sessionID, person, brokerCaller.JKT())
	introspection.Projects = []string{boundPrivate}
	introspection.ExpiresAt = time.Now().Add(time.Hour).Unix()
	broker.Says(brokerToken, introspection)
	signed := brokerCaller.Signed(t, http.MethodPost, origin+"/v1/interests/subscribe", brokerToken)
	inHouseHeader := http.Header{"Authorization": {signed.Header.Get("Authorization")}, "DPoP": {signed.Header.Get("DPoP")}}
	// The registration keeps the session's epoch, so B's relay of S runs on and writes no filter of
	// its own after this answer.
	inHouse := rig.sendAsync(t, b, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-edge", houseTopic), inHouseHeader)
	if answer := awaitAnswer(t, inHouse, "the in-house registration of "+sessionID+" through replica B"); answer.status != http.StatusOK {
		t.Fatalf("the in-house registration of %s through replica B was answered %d %s, want 200", sessionID, answer.status, answer.body)
	}
	rig.requireUnbound(t, sessionID, "after the in-house registration")
	awaitHeld(t, deliveries, "the hub's delivery of the in-house registration's record of "+sessionID+" to replica A")

	heartbeatFilter.Release()
	answer := awaitAnswer(t, heartbeat, "token "+token.id+"'s heartbeat of "+sessionID)
	requireNotBound(t, answer.status, answer.body, "token "+token.id+"'s heartbeat of "+sessionID+", refused through a replica whose copy had not applied the in-house registration")
	filter := rig.hub.consumerOf(t, sessionID).Config.FilterSubjects
	carries := slices.ContainsFunc(filter, func(subject string) bool {
		return slices.ContainsFunc(contracts.TopicForms(houseTopic), func(form string) bool {
			return bus.SubjectContains(subject, contracts.PrivateSubject(boundPrivate, form))
		})
	})
	if !carries {
		t.Errorf("after the refused heartbeat %s's consumer filters on %v, none of which holds %s's private form of %s, which the in-house registration's token lists",
			sessionID, filter, boundPrivate, houseTopic)
	}
	item, seq := rig.hub.storeIssueEvent(t, boundPrivate, privateIssue)
	if got, want := rig.hub.storedSubject(t, seq), contracts.PrivateSubject(boundPrivate, item.Topic); got != want {
		t.Fatalf("the stream holds the comment on %s on %s, want its private form %s", privateIssue, got, want)
	}
	plain.await(t, "the in-house client of "+sessionID+", whose registration's token lists "+boundPrivate+", for the comment on "+privateIssue, item.EventID)
}
