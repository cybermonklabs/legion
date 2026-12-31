//go:build testhooks

package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

const factsTopic = "notifications.github.acme.widgets.ci.>"

type factsChange struct {
	name   string
	change func(t *testing.T, next *expiryRig)
}

var factsChanges = []factsChange{
	{"a new table gives the repository another name", func(t *testing.T, next *expiryRig) {
		renames, err := ghrename.Parse("acme/widgets=acme/gadgets")
		if err != nil {
			t.Fatalf("read the new table of renames: %v", err)
		}
		next.relays.cfg.repositoryRenames = renames
	}},
	{"a release reads the facts from a message in another way", func(t *testing.T, next *expiryRig) {
		if err := next.deps.known.UpdateExpiry(testwait.Context(t), next.sessionID, func(record *session.KnownSession, _ uint64) error {
			for i := range record.Expiry.Owed {
				record.Expiry.Owed[i].AccessFacts = session.ExpiryAccessFacts{Projects: []string{"AS-THE-RELEASE-BEFORE-READ-IT"}}
			}
			return nil
		}); err != nil {
			t.Fatalf("leave the record as another release wrote it: %v", err)
		}
	}},
}

func (r *expiryRig) nextListener(t *testing.T, options ...session.KnownSessionsOption) *expiryRig {
	t.Helper()
	client := relayRigClient(t, r.url, bus.WithKeepInterval(backgroundReadsHeld))
	next := unwalkedExpiryRigOn(t, newRelayRigUnownedOnAs(t, client, r.url, relayPauseFirst, relayPauseMax, r.relays.cfg.edge), options...)
	next.sessionID, next.resume = r.sessionID, r.resume
	return next
}

func (c factsChange) owedBefore(t *testing.T) (next *expiryRig, first, second uint64) {
	t.Helper()
	rig := expiryRigOn(t, expiryRelay(t))
	rig.join(t, expirySession, factsTopic)
	_, item := expiryCIMail(t)
	data := marshalListenerEnvelope(t, item)
	first, second = rig.storeRaw(t, item.Topic, data), rig.storeRaw(t, item.Topic, data)
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "after the walk", first)

	next = rig.nextListener(t)
	c.change(t, next)
	next.pass(t, walkedAge+time.Hour)
	recorded := next.readExpiry(t, next.sessionID).Owed
	read := next.relays.expiryCandidate(next.sessionID, next.streamID(t), bus.StoredMessage{Sequence: second, Subject: item.Topic, Data: data}, checkedStoredFrame(t, item.Topic, data)).AccessFacts
	if len(recorded) != 1 || recorded[0].Sequence != first || recorded[0].AccessFacts.Equal(read) {
		t.Fatalf("UNKNOWN: the record owes %+v and the listener reads the facts %+v from the next message, want the message at %d with other facts", recorded, read, first)
	}
	return next, first, second
}

func TestALossIsToldWhereItsAccessFactsChangedBeforeTheAnswerToTheMessageBeforeIt(t *testing.T) {
	t.Parallel()
	for _, change := range factsChanges {
		for _, handed := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, and the later message is handed out: %t", change.name, handed), func(t *testing.T) {
				t.Parallel()
				rig, first, second := change.owedBefore(t)
				if handed {
					leaveUnconfirmed(t, rig.consumers, rig.sessionID, 2)
					standIn := rig.attach(t, nil)
					frames := standIn.receive(t, 2)
					standIn.reply(frames[1], bus.RelayReplyReceived)
					standIn.reply(frames[0], bus.RelayReplyDone)
					awaitAckState(t, rig.consumers, rig.sessionID, 1, first)
				} else {
					rig.answered(t, first)
				}
				rig.ageOut(t, second)
				rig.leave(t)
				rig.requireLoss(t, "after the later message expired unread", expiryReturn{topics: []string{factsTopic}}, second)
			})
		}
	}
}

func TestANoticeAfterChangedAccessFactsNamesOnlyTheMessageThatWasNotRead(t *testing.T) {
	t.Parallel()
	for _, change := range factsChanges {
		t.Run(change.name, func(t *testing.T) {
			t.Parallel()
			rig, first, second := change.owedBefore(t)
			leaveUnconfirmed(t, rig.consumers, rig.sessionID, 2)
			standIn := rig.attach(t, nil)
			frames := standIn.receive(t, 2)
			standIn.reply(frames[0], bus.RelayReplyReceived)
			standIn.reply(frames[1], bus.RelayReplyDone)
			awaitAckState(t, rig.consumers, rig.sessionID, 1, rig.resume)
			rig.leave(t)

			next := rig.nextListener(t)
			next.relays.cfg.repositoryRenames = rig.relays.cfg.repositoryRenames
			next.pass(t, walkedAge+2*time.Hour)
			next.ageOut(t, second)
			back := expiryReturn{topics: []string{factsTopic}, confirms: true}
			answer := next.comeBack(t, back)
			if !answer.gap || answer.key == nil {
				t.Fatalf("after the message at %d expired unread the answer tells no gap with a key: %s", first, answer.raw)
			}
			unread := []session.ExpiryKey{{StreamID: next.streamID(t), Sequence: first}}
			if named := next.reported(t, next.sessionID, *answer.key); !slices.Equal(named, unread) {
				t.Errorf("the notice names %+v, want the message at %d once, which expired unread, and not the one at %d, which the session has read", named, first, second)
			}
			next.requireNoLoss(t, "at the notice's confirmation", back.confirming(answer.key))
			next.takes(t)
			next.requireNoLoss(t, "after the session took a message", back)
		})
	}
}

func TestALossOfPrivateMailIsToldOnlyToASessionThatMayReadItNow(t *testing.T) {
	t.Parallel()
	const sessionID, path = "ses_mail_expiry", "/v1/interests/subscribe"
	lose := func(t *testing.T, send func(access *privateRig, body string) *httptest.ResponseRecorder) (*privateRig, *edgeClock, *expiryRig, uint64) {
		t.Helper()
		clock := &edgeClock{}
		access := newPrivateRigWith(t, privateRigOptions{now: clock.now, url: expiryURL(t), clock: newAheadClock()})
		access.relays.setOwned(false)
		rig := expiryRigOn(t, access.relayRig)
		rig.send = func(t *testing.T, body string) *httptest.ResponseRecorder {
			t.Helper()
			return send(access, body)
		}
		rig.join(t, sessionID, issueWild)
		lost := rig.store(t, privEvent)
		rig.pass(t, walkedAge)
		rig.ageOut(t, lost)
		access.makePrivate(t, "PRIV")
		return access, clock, rig, lost
	}
	t.Run("a session of the shared key", func(t *testing.T) {
		t.Parallel()
		access, _, rig, lost := lose(t, func(access *privateRig, body string) *httptest.ResponseRecorder {
			return access.callShared(t, http.MethodPost, path, body)
		})
		back := expiryReturn{topics: []string{issueWild}, resume: &rig.resume}
		rig.requireNoLoss(t, "to the shared key, with PRIV private", back)
		access.makePublic(t, "PRIV")
		rig.requireLoss(t, "to the shared key, once PRIV is public", back, lost)
	})
	t.Run("a member whose project check is over", func(t *testing.T) {
		t.Parallel()
		var token string
		access, clock, rig, lost := lose(t, func(access *privateRig, body string) *httptest.ResponseRecorder {
			if token == "" {
				token = mailTokenAt(access, sessionID, time.Now().UnixMilli(), "PRIV")
			}
			return access.call(t, http.MethodPost, token, path, body)
		})
		back := expiryReturn{topics: []string{issueWild}, resume: &rig.resume}
		clock.advance(mailProjectCheckLifetime)
		access.read(t)
		rig.requireNoLoss(t, "to the member, nine minutes after its check", back)
		token = mailTokenAt(access, sessionID, clock.now().UnixMilli(), "PRIV")
		rig.requireLoss(t, "to the member, after a fresh check", back, lost)
	})
}

func TestTheWalkRecordsAnAgentWithoutAProjectAsAnotherOnlyToTheOtherSessions(t *testing.T) {
	t.Parallel()
	const acting, beside = "ses_expiry_acting", "ses_expiry_beside"
	rig := expiryRigOn(t, expiryRelay(t))
	for _, sessionID := range []string{acting, beside} {
		rig.join(t, sessionID, issueWild)
	}
	event := issueEvent("PRIV", "comment.created", comment("PRIV-1", "a comment"))
	event.Actor = personThroughAgent(acting)
	message := rig.storeRaw(t, privEvent, routed(t, event, privEvent, ""))
	rig.pass(t, walkedAge)
	for sessionID, unplaced := range map[string]bool{acting: false, beside: true} {
		owed := rig.readExpiry(t, sessionID).Owed
		if len(owed) != 1 || owed[0].Sequence != message || owed[0].AccessFacts.Asks == nil || owed[0].AccessFacts.Asks.Unplaced != unplaced {
			t.Errorf("%s is owed %s, want the message at %d, which names another session: %t", sessionID, mustJSON(t, owed), message, unplaced)
		}
	}
}

func TestReviewMailHandedOutBeforeGoesOutWhileTheRecordsAreNotOpen(t *testing.T) {
	t.Parallel()
	for _, open := range []bool{true, false} {
		t.Run(fmt.Sprintf("open=%t", open), func(t *testing.T) {
			t.Parallel()
			rig := newExpiryRig(t)
			standIn := rig.attach(t, answerReceived)
			handedOut := rig.store(t, rig.inbox())
			standIn.receive(t, 1)
			rig.awaitStartJudged(t)
			standIn.close()
			rig.endRelay(t)
			behind := rig.store(t, rig.inbox())

			next := rig.nextListener(t)
			next.comeBack(t, expiryReturn{resume: &rig.resume})
			if !open {
				next.serve(new(session.KnownSessions))
			}
			shown := next.attach(t, answerReceived)
			var got []uint64
			over := time.After(20 * time.Second)
			for !slices.Contains(got, behind) {
				select {
				case frame := <-shown.frames:
					got = append(got, frame.seq)
				case <-over:
					t.Fatalf("after 20s the session has the messages %v, want %d and %d\n%s", got, handedOut, behind, next.harness.logs.String())
				}
			}
			t.Logf("the session has the messages %v", got)
		})
	}
}
