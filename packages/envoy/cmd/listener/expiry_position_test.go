package main

import (
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestALossIsToldWhereTheRelayStartsAnewDuringTheJudgement(t *testing.T) {
	t.Parallel()
	probe := &bucketWriteProbe{}
	rig := expiryRigOn(t, expiryRelay(t), session.WithKnownSessionBucketWrap(probe.wrap))
	rig.join(t, expirySession)
	lost := rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "before it is handed over", lost)
	first := rig.attach(t, answerReceived)
	first.receive(t, 1)
	look, err := rig.relays.lookAtOneExpiry(testwait.Context(t), rig.sessionID)
	if err != nil || look.answer == nil || look.answer.Relay == nil || look.answer.Position.Consumer != 1 || look.answer.Position.FloorConsumer != 0 {
		t.Fatalf("UNKNOWN: the look at the consumer is %+v (%v), want one delivery that waits for its answer at a relay here", look, err)
	}
	first.close()
	rig.relays.setOwned(false)
	rig.ageOut(t, lost)

	probe.set(func() {
		probe.beforeSend = func(_, key string) error {
			if key == rig.sessionID {
				return errWalkEnded
			}
			return nil
		}
	})
	rig.store(t, rig.inbox())
	rig.attach(t, answerReceived).receive(t, 1)
	testwait.Eventually(t, "the judgement at the new relay's start to fail", func() bool {
		return strings.Contains(rig.harness.logs.String(), "session relay could not judge the session's expired mail")
	})
	probe.set(func() { probe.beforeSend = nil })
	rig.requireOwed(t, "before the earlier judgement is written", lost)
	if err := rig.relays.reconcileExpiry(testwait.Context(t), rig.sessionID, rig.relays.expiryReadOf(rig.sessionID, look)); err != nil {
		t.Fatalf("write the judgement that began before the relay's start: %v", err)
	}
	rig.requireLoss(t, "after the judgement went on beside a new relay", expiryReturn{resume: &rig.resume}, lost)
}

func TestALossIsToldAfterAFrontGapWhoseAnswerCameBeforeItsWrite(t *testing.T) {
	t.Parallel()
	rig := newSlowCreateRig(t)
	back := expiryReturn{resume: &rig.resume}
	rig.requireNoLoss(t, "before any mail left", back)
	gone := rig.storeBeside(t)
	if err := rig.harness.client.JS().DeleteMsg(bus.Stream, gone); err != nil {
		t.Fatalf("remove the message at %d from the stream's front: %v", gone, err)
	}
	first := rig.store(t, rig.inbox())
	write := rig.reads.Withhold(knownRecordReads, rig.recordRead())
	t.Cleanup(write.Release)
	standIn := rig.attach(t, answerDone)
	if frame := standIn.receive(t, 1)[0]; frame.seq != first || frame.msg.Header.Get(bus.RelayHeaderGapStreamSeq) == "" {
		t.Fatalf("UNKNOWN: the first frame is of %d with the headers %v, want the message at %d with the front's gap", frame.seq, frame.msg.Header, first)
	}
	awaitAcked(t, rig.consumers, rig.sessionID, first)
	testwait.Receive(t, "the write of the front's gap to reach the record", write.Held())
	write.Release()
	rig.awaitReport(t)
	standIn.close()
	rig.relays.setOwned(false)

	told := rig.requireFront(t, "at the next registration", back, gone)
	rig.requireNoLoss(t, "at the confirmation", back.confirming(told))
	lost := rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "before it expires", lost)
	rig.ageOut(t, lost)
	rig.requireLoss(t, "after the loss, with the front's frame answered", back, lost)
}

func TestAMessageAnsweredWhileItsJudgementIsWrittenIsNotOwed(t *testing.T) {
	t.Parallel()
	probe := &bucketWriteProbe{}
	rig := expiryRigOn(t, expiryRelay(t), session.WithKnownSessionBucketWrap(probe.wrap))
	rig.join(t, expirySession)
	first, second, third := rig.store(t, rig.inbox()), rig.store(t, rig.inbox()), rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "before the mail is handed over", first)
	standIn := rig.attach(t, answerReceived)
	frames := standIn.receive(t, 3)
	rig.awaitStartJudged(t)
	standIn.reply(frames[0], bus.RelayReplyDone)
	awaitAckState(t, rig.consumers, rig.sessionID, 2, first)

	var answered atomic.Bool
	probe.set(func() {
		probe.beforeSend = func(_, key string) error {
			if key == rig.sessionID && answered.CompareAndSwap(false, true) {
				standIn.reply(frames[1], bus.RelayReplyDone)
				awaitAckState(t, rig.consumers, rig.sessionID, 1, second)
			}
			return nil
		}
	})
	if err := rig.relays.judgeExpiry(testwait.Context(t), rig.sessionID); err != nil {
		t.Fatalf("judge the record of %s: %v", rig.sessionID, err)
	}
	if !answered.Load() {
		t.Fatal("UNKNOWN: the judgement wrote nothing, so no answer came beside its write")
	}
	owed := rig.readExpiry(t, rig.sessionID)
	if owed.Owes(session.ExpiryKey{StreamID: rig.streamID(t), Sequence: second}) {
		t.Fatalf("the session answered the message at %d while the judgement was written, and its record owes %v", second, expirySequences(owed.Owed))
	}
	rig.leave(t)
	rig.ageOut(t, third)
	answer := rig.comeBack(t, expiryReturn{confirms: true})
	if !answer.gap || answer.key == nil {
		t.Fatalf("the message at %d expired unread and the answer tells no gap with a key: %s", third, answer.raw)
	}
	if named := rig.reported(t, rig.sessionID, *answer.key); slices.Contains(named, session.ExpiryKey{StreamID: rig.streamID(t), Sequence: second}) {
		t.Errorf("the notice names %+v, want no message that the session has read", named)
	}
}
