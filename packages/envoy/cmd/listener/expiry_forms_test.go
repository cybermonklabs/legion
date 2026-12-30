//go:build testhooks

package main

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	expiryNamed    = "ses_expiry_named"
	expiryFollower = "ses_expiry_follower"
	privateRecord  = "private.PRIV.notifications.dispatch.record.PRIV.PRIV-1.plan.recorded"
)

func (r *expiryRig) storeOnForm(t *testing.T, subject, msgID string) uint64 {
	t.Helper()
	msg := natsgo.NewMsg(subject)
	msg.Data = marshalListenerEnvelope(t, listenerTestEnvelope(contracts.LegacyAgentSubject(expiryNamed), "expiry-form-"+id.New()))
	if msgID != "" {
		msg.Header.Set(natsgo.MsgIdHdr, msgID)
	}
	ack, err := r.harness.client.JS().PublishMsg(msg)
	if err != nil {
		t.Fatalf("store a message on %s: %v", subject, err)
	}
	return ack.Sequence
}

func (r *expiryRig) as(sessionID string) *expiryRig {
	other := *r
	other.sessionID = sessionID
	return &other
}

func TestMailThatNamesOneSessionIsLostToThatSessionAlone(t *testing.T) {
	t.Parallel()
	mergeState := laneSubject(t, func() (string, error) { return native.MergeStateSubject("acme", "pub", "7", expiryNamed) })
	wake := laneSubject(t, func() (string, error) { return native.BrokerWakeSubject(expiryNamed) })
	notice := laneSubject(t, func() (string, error) { return native.NoticeSubject("INFRA", expiryNamed) })
	wakeID := laneSubject(t, func() (string, error) { return native.BrokerWakeMessageID(id.New()) })
	noticeID := laneSubject(t, func() (string, error) { return native.NoticeKeptMessageID(id.New()) })
	for _, row := range []struct {
		name, subject, msgID, follow string
		told                         bool
	}{
		{name: "Dispatch's copy", subject: formSubject(t, "INFRA", expiryNamed), follow: "notifications.dispatch.>", told: true},
		{name: "the merge state's copy", subject: mergeState, follow: mergeState, told: true},
		{name: "the broker's wake", subject: wake, msgID: wakeID, follow: wake, told: true},
		{name: "the listener's notice", subject: notice, msgID: noticeID, follow: notice, told: true},
		{name: "a copy under Dispatch's prefix that names no session", subject: formSubject(t, "INFRA", expiryNamed) + ".extra", follow: "notifications.dispatch.>"},
		{name: "a wake with no id of its writer, which delivery refuses", subject: wake, follow: wake},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if filter := sessionConsumerFilter(expiryFollower, []string{row.follow}); !slices.ContainsFunc(filter, func(filter string) bool { return bus.SubjectContains(filter, row.subject) }) {
				t.Fatalf("UNKNOWN: a follow of %s filters on %v, which does not cover %s", row.follow, filter, row.subject)
			}
			rig := expiryRigOn(t, expiryRelay(t))
			if copyrules.OnEnvoyLane(row.subject) {
				addStreamSubject(t, rig.harness.client.JS(), row.subject)
			}
			named, follower := rig.as(expiryNamed), rig.as(expiryFollower)
			named.join(t, expiryNamed)
			follower.join(t, expiryFollower, row.follow)
			sequence := rig.storeOnForm(t, row.subject, row.msgID)
			rig.pass(t, walkedAge)
			follower.requireOwed(t, "with a follow that covers the subject")
			if row.told {
				named.requireOwed(t, "with the message still stored", sequence)
			} else {
				named.requireOwed(t, "with the message still stored")
			}
			rig.ageOut(t, sequence)
			follower.requireNoLoss(t, "to the session with the follow", expiryReturn{topics: []string{row.follow}, resume: &follower.resume})
			if !row.told {
				named.requireNoLoss(t, "to the session that the copy is not for", expiryReturn{resume: &named.resume})
				return
			}
			told := named.requireLoss(t, "to the session that the subject names", expiryReturn{resume: &named.resume}, sequence)
			named.requireNoLoss(t, "at the confirmation", expiryReturn{resume: &named.resume}.confirming(told))
		})
	}
}

func registerWithTokenFor(access *privateRig, project string, members ...*expiryRig) {
	for _, member := range members {
		token := access.namedToken(member.sessionID, project)
		member.send = func(t *testing.T, body string) *httptest.ResponseRecorder {
			t.Helper()
			return access.call(t, http.MethodPost, token, "/v1/interests/subscribe", body)
		}
	}
}

func TestAPrivateRecordThatExpiresIsALossToTheSessionsThatFollowItsPublicForm(t *testing.T) {
	t.Parallel()
	const follow, other = "notifications.dispatch.record.PRIV.PRIV-1.>", "notifications.dispatch.record.PRIV.PRIV-2.>"
	access := newPrivateRigWith(t, privateRigOptions{url: expiryURL(t), clock: newAheadClock()})
	access.relays.setOwned(false)
	rig := expiryRigOn(t, access.relayRig)
	follower, elsewhere, tokenless := rig.as(expiryFollower), rig.as(expiryNamed), rig.as("ses_expiry_tokenless")
	registerWithTokenFor(access, "PRIV", follower, elsewhere)
	tokenless.send = func(t *testing.T, body string) *httptest.ResponseRecorder {
		t.Helper()
		return access.callShared(t, http.MethodPost, "/v1/interests/subscribe", body)
	}
	follower.join(t, follower.sessionID, follow)
	elsewhere.join(t, elsewhere.sessionID, other)
	tokenless.join(t, tokenless.sessionID, follow)
	event := routed(t, issueEvent("PRIV", "plan.recorded", map[string]string{"body": "private"}), privateRecord, "")
	bustest.CarryPrivateRecords(t, rig.harness.client.JS())
	sequence := rig.storeRaw(t, privateRecord, event)
	rig.pass(t, walkedAge)
	follower.requireOwed(t, "with the record still stored", sequence)
	elsewhere.requireOwed(t, "with a follow of another issue")
	rig.ageOut(t, sequence)
	follower.requireLoss(t, "to the session with the follow", expiryReturn{topics: []string{follow}, resume: &follower.resume}, sequence)
	elsewhere.requireNoLoss(t, "to the session that follows another issue", expiryReturn{topics: []string{other}, resume: &elsewhere.resume})
	tokenless.requireNoLoss(t, "to the session without a token", expiryReturn{topics: []string{follow}, resume: &tokenless.resume})
}

func TestAPrivateIssueEventThatExpiresIsALossToAStoppedFollowerWhoseTopicNamesNoProject(t *testing.T) {
	t.Parallel()
	const everything = "ses_expiry_everything"
	access := newPrivateRigWith(t, privateRigOptions{url: expiryURL(t), clock: newAheadClock()})
	access.relays.setOwned(false)
	rig := expiryRigOn(t, access.relayRig)
	keyWild, all, elsewhere := rig.as(expiryFollower), rig.as(everything), rig.as(expiryNamed)
	registerWithTokenFor(access, "PRIV", keyWild, all, elsewhere)
	keyWild.join(t, expiryFollower, issueKeyWild)
	all.join(t, everything, issueWild)
	elsewhere.join(t, expiryNamed, issueKeyWildElse)
	for _, stopped := range []*expiryRig{keyWild, all, elsewhere} {
		stopped.leave(t)
	}
	event := routed(t, issueEvent("PRIV", "comment.created", comment("PRIV-1", "a comment")), privateLaneEvent, "")
	sequence := rig.storeRaw(t, privateLaneEvent, event)
	rig.pass(t, walkedAge)
	keyWild.requireOwed(t, "with a follow of every issue key", sequence)
	all.requireOwed(t, "with a follow that takes both public spellings of the event", sequence)
	elsewhere.requireOwed(t, "with a follow of another event type")
	rig.ageOut(t, sequence)
	keyWild.requireLoss(t, "to the session that follows every issue key", expiryReturn{topics: []string{issueKeyWild}, resume: &keyWild.resume}, sequence)
	elsewhere.requireNoLoss(t, "to the session that follows another event type", expiryReturn{topics: []string{issueKeyWildElse}, resume: &elsewhere.resume})
}

func TestMailThatNamesAnotherSessionIsNoLossToOneThatHasCaughtUp(t *testing.T) {
	t.Parallel()
	const follow = "notifications.dispatch.>"
	rig := expiryRigOn(t, expiryRelay(t))
	rig.join(t, expiryNamed)
	rig.join(t, expiryFollower, follow)
	first := rig.store(t, privEvent)
	other := rig.storeOnForm(t, formSubject(t, "INFRA", expiryNamed), "")
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "after the walk", first)
	if frame := rig.attach(t, answerDone).receive(t, 1)[0]; frame.seq != first {
		t.Fatalf("UNKNOWN: the session was sent the message at %d, want the one at %d", frame.seq, first)
	}
	awaitAcked(t, rig.consumers, rig.sessionID, first)
	if err := rig.relays.judgeExpiry(testwait.Context(t), rig.sessionID); err != nil {
		t.Fatalf("judge the record of %s: %v", rig.sessionID, err)
	}
	if record := rig.readExpiry(t, expiryFollower); len(record.Open)+len(record.Owed) != 0 {
		t.Fatalf("with its one message answered and no older mail waiting, the session's record holds the open sets %+v and owes %+v, want neither", record.Open, record.Owed)
	}
	rig.relays.setOwned(false)
	rig.ageOut(t, other)
	rig.leave(t)
	rig.requireNoLoss(t, "once the other session's message has left", expiryReturn{topics: []string{follow}, resume: &rig.resume})
}

func TestAFollowTakesNoMailThatNamesAnotherSession(t *testing.T) {
	t.Parallel()
	reach := expiryReachOf(session.KnownSession{SessionID: expiryFollower, Topics: []string{"notifications.dispatch.>"}})
	for _, row := range []struct {
		subject string
		want    bool
	}{
		{privEvent, true},
		{privateRecord, true},
		{contracts.LegacyAgentSubject(expiryFollower), true},
		{formSubject(t, "INFRA", expiryFollower), true},
		{formSubject(t, "INFRA", expiryNamed), false},
		{formSubject(t, "INFRA", expiryFollower) + ".extra", false},
	} {
		if got := reach.takes("stream", bus.StoredMessage{Subject: row.subject, Sequence: 1}); got != row.want {
			t.Errorf("a session that follows all of Dispatch takes a message on %s: %t, want %t", row.subject, got, row.want)
		}
	}
}
