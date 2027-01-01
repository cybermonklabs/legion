//go:build testhooks

package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestALossIsToldOnceWhereAnotherListenerTakesTheSessionOver(t *testing.T) {
	t.Parallel()
	first := expiryRigOn(t, expiryRelay(t))
	first.joinAs(t, expirySession, expiryReturn{confirms: true})
	second := expiryRigOn(t, expiryRelay(t))
	second.sessionID, second.resume = first.sessionID, first.resume
	lost, next := first.store(t, first.inbox()), first.store(t, first.inbox())
	first.pass(t, walkedAge)
	first.requireOwed(t, "before the takeover", lost)
	silent := first.attach(t, answerReceived)
	silent.receive(t, 2)
	silent.close()
	first.relays.clearOwned(nil)
	first.ageOut(t, lost)

	if frame := second.attach(t, answerDone).receive(t, 1)[0]; frame.seq != next {
		t.Fatalf("UNKNOWN: the listener that took over sent the message at %d first, want the one at %d", frame.seq, next)
	}
	awaitAcked(t, second.consumers, second.sessionID, next)
	second.requireToldOnce(t, "after the takeover", expiryReturn{resume: &first.resume}, lost)
	first.requireNoLoss(t, "at the first listener again", expiryReturn{resume: &first.resume})
}

func TestAFrameThatIsHeldBackUntilItExpiresIsALoss(t *testing.T) {
	t.Parallel()
	clock := &edgeClock{}
	access := newPrivateRigWith(t, privateRigOptions{now: clock.now, url: expiryURL(t), clock: newAheadClock()})
	access.relays.clearOwned(nil)
	rig := expiryRigOn(t, access.relayRig)
	token := access.namedToken(privIntruder, "INFRA")
	rig.send = func(t *testing.T, body string) *httptest.ResponseRecorder {
		t.Helper()
		return access.call(t, http.MethodPost, token, "/v1/interests/subscribe", body)
	}
	rig.joinAs(t, privIntruder, expiryReturn{confirms: true})
	held := rig.storeProjectMail(t, "PRIV")
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "before it is held back", held)
	clock.advance(privateProjectsStale + time.Second)
	standIn := rig.attach(t, answerDone)
	behind := rig.store(t, rig.inbox())
	if frame := standIn.receive(t, 1)[0]; frame.seq != behind {
		t.Fatalf("UNKNOWN: the host was sent the message at %d while the private projects are unread, want only the one at %d", frame.seq, behind)
	}
	rig.ageOut(t, held)
	access.read(t)
	next := rig.storeProjectMail(t, "INFRA")
	if frame := standIn.receive(t, 1)[0]; frame.seq != next {
		t.Fatalf("UNKNOWN: the host was sent the message at %d, want only the one at %d", frame.seq, next)
	}
	awaitAcked(t, rig.consumers, rig.sessionID, next)
	rig.requireToldOnce(t, "after the held message expired", expiryReturn{resume: &rig.resume}, held)
}

func TestMailThatAListenerWithoutExpiryRecordsHandsOverIsJudgedByTheConsumer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		answers bool
	}{{"the session answers both messages", true}, {"the session answers the first message alone", false}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newExpiryRig(t)
			older := expiryRelay(t)
			if older.relays.cfg.known != nil {
				t.Fatal("UNKNOWN: the older listener's relay keeps expiry records")
			}
			first, second := rig.store(t, rig.inbox()), rig.store(t, rig.inbox())
			rig.pass(t, walkedAge)
			rig.requireOwed(t, "before the older listener hands it over", first)
			standIn := startSessionStandIn(t, rig.url, rig.sessionID, func(frame relayedFrame) []string {
				if frame.seq == first || row.answers {
					return answerDone(frame)
				}
				return answerReceived(frame)
			})
			older.relays.setOwned(endlessTerm())
			standIn.receive(t, 2)
			if row.answers {
				awaitAcked(t, rig.consumers, rig.sessionID, second)
			} else {
				awaitAckState(t, rig.consumers, rig.sessionID, 1, first)
			}
			older.relays.clearOwned(nil)
			rig.relays.setOwned(endlessTerm())
			answered := session.ExpiryKey{StreamID: rig.streamID(t), Sequence: first}
			testwait.Eventually(t, "the listener that took over to judge the record by the consumer", func() bool {
				record, held := rig.deps.known.Get(rig.sessionID)
				return held && !record.Expiry.Owes(answered)
			})
			rig.pass(t, walkedAge+presenceInterval)
			rig.relays.clearOwned(nil)
			rig.ageOut(t, second)
			rig.leave(t)
			back := expiryReturn{resume: &rig.resume}
			if row.answers {
				rig.requireNoLoss(t, "with both messages answered", back)
				return
			}
			rig.requireToldOnce(t, "with the second message gone unread", back, second)
		})
	}
}
