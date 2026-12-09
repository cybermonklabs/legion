package main

// A held role message whose last forward's outcome the lane did not learn, on the take-over
// record of a moved role (takeoverRecordLife, one hour) and its resolution fence
// (roles.ForwardFenceAge): the pinned retry obeys the fence, a late forward is withdrawn as the
// publish route withdraws one (withdrawLateForward), and no path keeps the message or forwards it
// to another holder before that forward is made once more. Each row runs one listener on
// crashRig: its clock (cfg.now) is the row's to move, a previous holder registered through the
// routes of the machine whose listener is gone (crashRig.away) has a consumer and a session
// record and no relay, and a session the rig relays reads its own consumer through the session
// relay.

import (
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

// laneForwardsOf counts the listener's forwards of the role message whose summary is message -
// every one but a kept copy's, which carries the time it was kept - and holds the first of them
// inside the listener's forward, at the head of its holder's queue, until release
// (crashRig.holdForwardOf); held is closed once it waits.
func laneForwardsOf(rig *crashRig, message string) (held <-chan struct{}, release func(), forwards *atomic.Int32) {
	forwards = &atomic.Int32{}
	held, release = rig.holdForwardOf(func(item contracts.Envelope) bool {
		if item.PayloadSummary != message || item.KeptAt != nil {
			return false
		}
		return forwards.Add(1) == 1
	})
	return held, release, forwards
}

// loseFirstAcknowledgementOf loses the acknowledgement of the listener's first forward of message,
// which the stream stored: then runs, when it is not nil, and the forward answers the error of an
// acknowledgement that never came (bus.ErrForwardNotStored). That leaves the stream's copy
// unknown, so the lane holds the message pinned to that holder (roleForwarder.finish).
func loseFirstAcknowledgementOf(rig *crashRig, message string, then func()) {
	var lost atomic.Bool
	rig.afterStoreOf(func(item contracts.Envelope, ack bus.StoredAck) (bus.StoredAck, error) {
		if item.PayloadSummary != message || item.KeptAt != nil || !lost.CompareAndSwap(false, true) {
			return ack, nil
		}
		if then != nil {
			then()
		}
		return bus.StoredAck{}, fmt.Errorf("%w: the acknowledgement was lost", bus.ErrForwardNotStored)
	})
}

// copiesOn is every envelope of eventID the stream holds on sessionID's own agent subject.
func copiesOn(rig *crashRig, sessionID, eventID string) []storedEnvelope {
	rig.t.Helper()
	var copies []storedEnvelope
	for _, stored := range rig.stored(contracts.LegacyAgentSubject(sessionID)) {
		if stored.item.EventID == eventID {
			copies = append(copies, stored)
		}
	}
	return copies
}

// requireOneCopyOn fails t unless the stream holds exactly one envelope of eventID on sessionID's
// own subject, and that one is a kept copy's forward (it carries the time the copy was kept) when
// kept says so, or the lane's own forward otherwise; it returns that envelope.
func requireOneCopyOn(t *testing.T, rig *crashRig, sessionID, eventID string, kept bool, what string) storedEnvelope {
	t.Helper()
	copies := copiesOn(rig, sessionID, eventID)
	if len(copies) != 1 || (copies[0].item.KeptAt != nil) != kept {
		shown := make([]string, len(copies))
		for i, stored := range copies {
			shown[i] = fmt.Sprintf("seq %d kept_at %v", stored.seq, stored.item.KeptAt != nil)
		}
		t.Fatalf("%s: the stream holds %d copies of %s on %s's subject (%v), want one, a kept copy's forward %t",
			what, len(copies), eventID, sessionID, shown, kept)
	}
	return copies[0]
}

// keptCopiesOf is how many copies of eventID role's kept lane holds that are no withdrawal mark
// (isWithdrawnFrame): a takeover pass's or the session relay's copy of a frame, or a keep's.
func keptCopiesOf(t *testing.T, rig *crashRig, role, eventID string) int {
	t.Helper()
	return countStoredMatching(t, rig, bus.KeptRoleSubject(role), func(stored bus.StoredMessage) bool {
		frame, err := readRoleFrame(stored.Data)
		if err != nil {
			return false
		}
		item := frame.envelope()
		return item.EventID == eventID && !isWithdrawnFrame(item.DedupeKey, stored.MsgID, role)
	})
}

// endTakeoverRecord moves the row's clock past the life of role's takeover record from previous
// and sweeps until a pass finishes it, as the listener's own five-minute sweeps would: a pass that
// found neither the previous holder's consumer nor a resume record of its floor leaves the record
// to the next sweep (runTakeoverPass, FloorMissed).
func endTakeoverRecord(t *testing.T, rig *crashRig, role, previous string) {
	t.Helper()
	rig.clock.advance(takeoverRecordLife + roleWakeInterval)
	for range 3 {
		rig.sweep(rig.cfg(), role)
		if rig.onlyRecord(role, previous).Finished {
			return
		}
	}
	t.Fatalf("the record %+v did not end in three sweeps", rig.onlyRecord(role, previous))
}

// deleteSessionRecord removes sessionID's record from the session bucket, as its unregistration
// does, and waits until the listener's cache no longer reads it live.
func deleteSessionRecord(t *testing.T, rig *crashRig, sessionID string) {
	t.Helper()
	sessions, err := rig.harness.client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	if err := sessions.Delete(sessionID); err != nil {
		t.Fatalf("delete %s's session record: %v", sessionID, err)
	}
	waitFor(t, "the listener's cache to read "+sessionID+" gone", func() bool {
		_, state := rig.harness.sessions.Lookup(sessionID)
		return state != session.Live
	})
}

// A held forward of a role that moved, inside the take-over record's hour, stays the same
// forward to the former holder: the message's first forward to A was stored after B's claim and
// its acknowledgement was lost, and the lane's clock moves on, short of the fence, before the next
// attempt. That attempt goes to A again under the same message id, which the stream drops as the
// duplicate it is, and the next pass of B's take-over record copies A's one stored frame to the
// role's kept lane, whose handover forwards it to B. B receives the message once, and the stream
// holds the retries' one copy on A's subject and, on B's, only the copy the take-over made. A lane
// that judged the pinned retry late inside the fence would withdraw A's frame and forward a copy of
// its own to B.
func TestAHeldForwardOfAMovedRoleReachesTheCurrentHolderOnceBeforeTheTakeOverRecordEnds(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	const a, b, role, message = "ses_p1_a", "ses_p1_b", "p1", "a held forward inside the take-over record's hour"
	rig.gone(a)
	rig.claim(rig.away, a, role)
	next := rig.relayed(b, answerDone)
	held, release, _ := laneForwardsOf(rig, message)
	loseFirstAcknowledgementOf(rig, message, func() { rig.clock.advance(roles.ForwardFenceAge - roleWakeInterval) })

	item := rig.onLane(role, message)
	testwait.Receive(t, "the forward to "+a+" to reach the hold", held)
	rig.claim(rig.mux, b, role)
	rig.idle(rig.cfg(), role)
	release()
	rig.cfg().roleForwards.settled(t)
	rig.sweep(rig.cfg(), role)

	heardOnceThroughHandover(t, rig, next, b, role, "the role's holder "+b, message, item.EventID)
	requireOneCopyOn(t, rig, a, item.EventID, false, "the retries of the forward to "+a)
	requireOneCopyOn(t, rig, b, item.EventID, true, "the take-over's copy for "+b)
	if marks := withdrawalMarks(t, rig, role, item.EventID); marks != 0 {
		t.Fatalf("the kept lane holds %d withdrawal marks of %s, want none inside the fence:\n%s", marks, item.EventID, rig.harness.logs.String())
	}
}

// A held forward of a role that moved recovers past the fence after B's take-over record has
// ended: A keeps its session record and its consumer and has no relay, the message's first forward
// to A waited inside the listener while B claimed the role and the record's passes ended it, and
// then the stream stored it with its acknowledgement lost. The next attempt is the pinned forward,
// past its resolution's fence: it is made once more, which gives the frame's sequence, the lane
// withdraws that frame (withdrawLateForward) since the claim names B, and forwards the message to
// B. The withdrawal mark stands on the kept lane, A's withdrawn frame stays on its subject and no
// session relays it - A's relay, when A comes back, meets it as the mark's duplicate - and B
// receives the message once. The stream holds one copy on each holder's subject. A pinned forward
// that ignored the fence would go to A once more and be counted delivered, and B would never
// receive the message.
func TestAHeldForwardOfAMovedRoleReachesTheCurrentHolderOnceAfterTheTakeOverRecordEnds(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	const a, b, role, message = "ses_p2_a", "ses_p2_b", "p2", "a held forward past the take-over record's end"
	rig.gone(a)
	rig.claim(rig.away, a, role)
	next := rig.relayed(b, answerDone)
	held, release, _ := laneForwardsOf(rig, message)
	loseFirstAcknowledgementOf(rig, message, nil)

	item := rig.onLane(role, message)
	testwait.Receive(t, "the forward to "+a+" to reach the hold", held)
	rig.claim(rig.mux, b, role)
	rig.idle(rig.cfg(), role)
	endTakeoverRecord(t, rig, role, a)
	release()
	rig.cfg().roleForwards.settled(t)

	heardOnceThroughHandover(t, rig, next, b, role, "the role's holder "+b, message, item.EventID)
	withdrawn := requireOneCopyOn(t, rig, a, item.EventID, false, "the withdrawn frame on "+a+"'s subject")
	requireOneCopyOn(t, rig, b, item.EventID, false, "the lane's forward to "+b)
	if marks := withdrawalMarks(t, rig, role, item.EventID); marks != 1 {
		t.Fatalf("the kept lane holds %d withdrawal marks of %s, want 1:\n%s", marks, item.EventID, rig.harness.logs.String())
	}
	if copies := keptCopiesOf(t, rig, role, item.EventID); copies != 0 {
		t.Fatalf("the kept lane holds %d copies of %s beside its mark, want none", copies, item.EventID)
	}
	comeBack(t, rig, a, role, message, withdrawn.seq, false)
	if again := framesOf(rig.throughHandover(next, b, role), message); len(again) != 0 {
		t.Fatalf("%s received the message %d times more once %s's relay met its withdrawn frame, want none", b, len(again), a)
	}
}

// Past the fence, a held forward whose former holder's relay copied it ends forwarded: the
// message's first forward to A waited inside the listener while B claimed the role and the lane's
// clock passed the fence and the forward's wait, and the stream then stored it on A's subject with
// its acknowledgement lost. A's relay reads that frame, copies it to the role's kept lane, whose
// handover forwards it to B. The pinned forward is made once more, its copy is judged stored past
// the fence, and the lane publishes its withdrawal mark, which the stream answers as the duplicate
// of the relay's copy: the copy stands, so the message ends forwarded with no forward to B. B
// receives it once, A none, and B's subject holds only the kept copy's forward.
func TestAHeldForwardWhoseFormerHoldersRelayCopiedItEndsForwardedOnce(t *testing.T) {
	t.Parallel()
	t.Run("a failed withdrawal read holds the pin until the takeover copy is known", withdrawalReadFailureKeepsTheCopiedForward)
	t.Run("ambiguous_withdrawal_reaches_returning_holder_once", ambiguousWithdrawalReachesReturningHolderOnce)
	rig := newCrashRig(t)
	const a, b, role, message = "ses_p3_a", "ses_p3_b", "p3", "a held forward the former holder's relay copied"
	previous := rig.relayed(a, answerDone)
	rig.claim(rig.mux, a, role)
	next := rig.relayed(b, answerDone)
	held, release, forwards := laneForwardsOf(rig, message)
	loseFirstAcknowledgementOf(rig, message, nil)
	// The withdrawal waits for the relay's copy, so the copy lands first in every run.
	copied := make(chan struct{})
	var copiedOnce sync.Once
	letWithdraw := func() { copiedOnce.Do(func() { close(copied) }) }
	t.Cleanup(letWithdraw)
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{beforeWithdraw: func(r string, _ uint64) {
		if r == role {
			<-copied
		}
	}})

	item := rig.onLane(role, message)
	testwait.Receive(t, "the forward to "+a+" to reach the hold", held)
	rig.claim(rig.mux, b, role)
	rig.idle(rig.cfg(), role)
	rig.clock.advance(roles.ForwardFenceAge + listenerLaneForwardTimeout)
	release()
	waitFor(t, a+"'s relay to copy the frame to the role's kept lane", func() bool {
		return keptCopiesOf(t, rig, role, item.EventID) == 1
	})
	letWithdraw()
	rig.cfg().roleForwards.settled(t)
	rig.idle(rig.cfg(), role)

	heardOnceThroughHandover(t, rig, next, b, role, "the role's holder "+b, message, item.EventID)
	if got := framesOf(rig.throughHandover(previous, a, role), message); len(got) != 0 {
		t.Fatalf("%s, which no longer holds the role, received the message %d times, want none", a, len(got))
	}
	requireOneCopyOn(t, rig, a, item.EventID, false, "the forward to "+a)
	requireOneCopyOn(t, rig, b, item.EventID, true, "the relay's copy for "+b)
	if marks := withdrawalMarks(t, rig, role, item.EventID); marks != 0 {
		t.Fatalf("the kept lane holds %d withdrawal marks of %s, want none: the relay's copy came first", marks, item.EventID)
	}
	if got := forwards.Load(); got != 2 {
		t.Fatalf("the lane made %d forwards of the message, want 2: the first, and the same forward once more:\n%s", got, rig.harness.logs.String())
	}
}

// A pinned forward past the fence is not made to its holder as a delivery and is never queued
// pinned again: inside the take-over record's hour but past the resolution's fence, the message's
// first forward to A (no relay) waited inside the listener while B claimed the role and the lane's
// clock passed the fence and the forward's wait, and the stream then stored it with its
// acknowledgement lost. The next attempt makes that forward once more, which gives the frame's
// sequence; the copy was stored past the fence, so the lane withdraws it, since the claim names B,
// resolves the holder again and forwards the message to B. B receives it once, and a later pass of
// the record meets the mark and copies nothing, so B receives it no second time. The lane makes
// three forwards in all: a pinned forward queued again past the fence would go round the holder's
// worker without end.
func TestAPinnedForwardPastTheFenceIsWithdrawnAndResolvedAgain(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	const a, b, role, message = "ses_p4_a", "ses_p4_b", "p4", "a pinned forward past its fence"
	rig.gone(a)
	rig.claim(rig.away, a, role)
	next := rig.relayed(b, answerDone)
	held, release, forwards := laneForwardsOf(rig, message)
	loseFirstAcknowledgementOf(rig, message, nil)

	item := rig.onLane(role, message)
	testwait.Receive(t, "the forward to "+a+" to reach the hold", held)
	rig.claim(rig.mux, b, role)
	rig.idle(rig.cfg(), role)
	rig.clock.advance(roles.ForwardFenceAge + listenerLaneForwardTimeout)
	release()
	rig.cfg().roleForwards.settled(t)

	heardOnceThroughHandover(t, rig, next, b, role, "the role's holder "+b, message, item.EventID)
	if marks := withdrawalMarks(t, rig, role, item.EventID); marks != 1 {
		t.Fatalf("the kept lane holds %d withdrawal marks of %s, want 1:\n%s", marks, item.EventID, rig.harness.logs.String())
	}
	if got := forwards.Load(); got != 3 {
		t.Fatalf("the lane made %d forwards of the message, want 3: the first, the same forward once more, and the one to %s:\n%s",
			got, b, rig.harness.logs.String())
	}
	rig.sweep(rig.cfg(), role)
	if again := framesOf(rig.throughHandover(next, b, role), message); len(again) != 0 {
		t.Fatalf("%s received the message %d times more after a pass of the take-over record, want none", b, len(again))
	}
	requireOneCopyOn(t, rig, a, item.EventID, false, "the withdrawn frame on "+a+"'s subject")
	requireOneCopyOn(t, rig, b, item.EventID, false, "the lane's forward to "+b)
}

// A forward the stream stored past its fence is no failure of the message: the forward to A
// waited inside the listener while B claimed the role and the lane's clock passed the fence and
// the forward's wait, and the stream then stored it on A's subject and acknowledged it. The lane
// withdraws that late frame and forwards the message to B, which receives it once, and no
// delivery_failed exception names it: the message was delivered, not lost.
func TestAForwardStoredPastItsFenceIsHeldAndReachesTheCurrentHolderWithNoException(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	const a, b, role, message = "ses_p5_a", "ses_p5_b", "p5", "a forward stored past its fence"
	rig.gone(a)
	rig.claim(rig.away, a, role)
	next := rig.relayed(b, answerDone)
	exceptions := subscribeExceptionFrames(t, rig.harness.client, bus.ExceptionTopicPrefix+">")
	held, release := rig.holdForward(message)

	item := rig.onLane(role, message)
	testwait.Receive(t, "the forward to "+a+" to reach the hold", held)
	rig.claim(rig.mux, b, role)
	rig.idle(rig.cfg(), role)
	rig.clock.advance(roles.ForwardFenceAge + listenerLaneForwardTimeout)
	release()
	rig.cfg().roleForwards.settled(t)

	heardOnceThroughHandover(t, rig, next, b, role, "the role's holder "+b, message, item.EventID)
	for _, exception := range exceptionFramesThroughMarker(t, rig.harness.client, exceptions, item.Topic) {
		if payload := exceptionPayloadOf(t, exception); payload.EventID == item.EventID {
			t.Fatalf("a %s exception names the message %s, which reached %s: %+v", payload.Reason, item.EventID, b, payload)
		}
	}
	if got := countLogged(rig.harness.logs.String(), "listener role forward failed", item.EventID); got != 0 {
		t.Fatalf("the message logged %d failed forwards, want none:\n%s", got, rig.harness.logs.String())
	}
	requireOneCopyOn(t, rig, a, item.EventID, false, "the late frame on "+a+"'s subject")
	requireOneCopyOn(t, rig, b, item.EventID, false, "the lane's forward to "+b)
}

// A message whose last forward's outcome is unknown is forwarded once more before it is kept:
// the stream stored its forward to its holder A, whose relay delivers it, the acknowledgement was
// lost, and the listener stopped before the next attempt. At the stop the held message makes that
// same forward once more, which the stream answers as the duplicate it is, so the message ends
// forwarded: the stream holds one copy, on A's subject, the kept lane none, and A receives it
// once. A keep with no forward once more would leave a second copy on the role's kept lane.
func TestAMessageWhoseLastForwardIsUnknownIsForwardedOnceMoreBeforeItIsKept(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	const a, role, message = "ses_o1_a", "o1", "a held message kept at the stop"
	holder := rig.relayed(a, answerDone)
	rig.claim(rig.mux, a, role)
	forwarder := rig.cfg().roleForwards
	loseFirstAcknowledgementOf(rig, message, forwarder.stopHolding)

	item := rig.onLane(role, message)
	waitFor(t, "the held message to park at the stop", func() bool {
		return countLogged(rig.harness.logs.String(), roleParkedLine, item.EventID) == 1
	})
	forwarder.keepHeldNow()
	forwarder.settled(t)

	heardOnceThroughHandover(t, rig, holder, a, role, "the role's holder "+a, message, item.EventID)
	requireOneCopyOn(t, rig, a, item.EventID, false, "the forward to "+a)
	if copies := keptCopiesOf(t, rig, role, item.EventID); copies != 0 {
		t.Fatalf("the kept lane holds %d copies of %s, want none: its forward once more ended it:\n%s", copies, item.EventID, rig.harness.logs.String())
	}
}

// A message whose last forward's outcome is unknown is forwarded once more before it goes to
// another holder: its forward to A stored nothing and answered no outcome, A's session record was
// deleted and B claimed the role meanwhile, which wrote B's takeover record of A. The next attempt
// finds A with no record and first makes that same forward once more, under the same message id to
// A's subject, whose answer says a copy stands there, stored inside its fence. B's takeover record
// copies it (takeoverCopiesFrom), so it is the message's delivery: the message ends forwarded, with
// no forward to B, and the record's next pass copies the copy to the kept lane, whose handover
// forwards it to B. The stream holds one copy on A's subject and on B's only the take-over's, and B
// receives the message once. A lane that went to B at once would leave A's subject with no copy of
// the forward it made there, and one that then forwarded to B as well would hand B two copies.
func TestAMessageWhoseLastForwardIsUnknownIsForwardedOnceMoreBeforeItGoesToAnotherHolder(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	const a, b, role, message = "ses_o2_a", "ses_o2_b", "o2", "a held message whose pinned holder is gone"
	rig.gone(a)
	rig.claim(rig.away, a, role)
	next := rig.relayed(b, answerDone)
	held, release, forwards := laneForwardsOf(rig, message)
	var unsent atomic.Bool
	rig.unsentOf(func(item contracts.Envelope) error {
		if item.PayloadSummary != message || item.KeptAt != nil || !unsent.CompareAndSwap(false, true) {
			return nil
		}
		return fmt.Errorf("%w: the flush after the publish failed", bus.ErrForwardNotStored)
	})

	item := rig.onLane(role, message)
	testwait.Receive(t, "the forward to "+a+" to reach the hold", held)
	deleteSessionRecord(t, rig, a)
	rig.claim(rig.mux, b, role)
	rig.idle(rig.cfg(), role)
	release()
	rig.cfg().roleForwards.settled(t)
	rig.sweep(rig.cfg(), role)

	heardOnceThroughHandover(t, rig, next, b, role, "the role's holder "+b, message, item.EventID)
	requireOneCopyOn(t, rig, a, item.EventID, false, "the forward once more to "+a)
	requireOneCopyOn(t, rig, b, item.EventID, true, "the take-over's copy for "+b)
	if marks := withdrawalMarks(t, rig, role, item.EventID); marks != 0 {
		t.Fatalf("the kept lane holds %d withdrawal marks of %s, want none: B's takeover copies it", marks, item.EventID)
	}
	if got := forwards.Load(); got != 2 {
		t.Fatalf("the lane made %d forwards of the message, want 2: the first and the same forward once more, none to %s:\n%s",
			got, b, rig.harness.logs.String())
	}
}

// A held message at its hold bound is forwarded once more before it is kept: the stream
// stored its forward to its holder A, whose relay delivers it, the acknowledgement was lost, and
// the lane's clock reached the hold bound (roleHoldBound) before the next attempt, still inside
// the stream's duplicate window. The keep under held_past_bound first makes that forward once
// more, which the stream answers as the duplicate it is, and the message ends forwarded: the
// stream holds one copy, on A's subject, the kept lane none, and A receives it once. A keep with
// no forward once more would leave a second copy on the role's kept lane.
func TestAHeldMessagePastItsBoundIsForwardedOnceMoreBeforeItIsKept(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	// Hold the listener's age clock still: advancing it by roleHoldBound must reach equality,
	// not that bound plus the wall time spent publishing and reading the holder's record.
	rig.clock.holdAt(time.Now().Truncate(time.Millisecond))
	const a, role, message = "ses_o3_a", "o3", "a held message at its hold bound"
	holder := rig.relayed(a, answerDone)
	rig.claim(rig.mux, a, role)
	loseFirstAcknowledgementOf(rig, message, func() { rig.clock.advance(roleHoldBound) })

	item := rig.onLane(role, message)
	// Also observe a refusal at the hold bound, so an inclusive guard fails the forward-count
	// assertion below rather than waiting for the unresolved message to end at the stop.
	// The cause distinguishes this refusal from any hold of the first lost acknowledgement.
	waitFor(t, "the held message to end or its final pinned forward to be refused at the hold bound", func() bool {
		logs := rig.harness.logs.String()
		refused := linesIn(logs, roleHeldLine, map[string]any{"event_id": item.EventID, "error": errPastHoldBound.Error()})
		return countLogged(logs, hourForwardLine, item.EventID)+endsOf(logs, item.EventID) > 0 || len(refused) > 0
	})
	if got := countLogged(rig.harness.logs.String(), hourForwardLine, item.EventID); got != 1 {
		t.Fatalf("the message ended forwarded %d times, want 1: its final pinned forward must be allowed at the exact hold bound %s:\n%s",
			got, roleHoldBound, rig.harness.logs.String())
	}
	rig.cfg().roleForwards.settled(t)

	heardOnceThroughHandover(t, rig, holder, a, role, "the role's holder "+a, message, item.EventID)
	requireOneCopyOn(t, rig, a, item.EventID, false, "the forward to "+a)
	if copies := keptCopiesOf(t, rig, role, item.EventID); copies != 0 {
		t.Fatalf("the kept lane holds %d copies of %s, want none: its forward once more ended it:\n%s", copies, item.EventID, rig.harness.logs.String())
	}
}

// A message whose stored copy the lane withdrew from its holder A reaches A once when the
// resolution after the withdrawal finds the role back with A: the message's first forward to A
// waited inside the listener while B claimed the role and the lane's clock passed the fence and
// the forward's wait, and the stream then stored it on A's subject. A's relay meets that frame
// while B holds the role and copies it to the kept lane, which the row holds back until the lane's
// withdrawal mark stands, so the relay's copy is the mark's duplicate and A's relay acknowledges
// the frame with no delivery; A claims the role back just before the mark is published. The
// resolution then names A, whose forward under the same message id meets the withdrawn frame as a
// duplicate: the lane finds the mark and forwards the frame past it (forwardPastLateFrame), as the
// publish route does, under the next id of the chain (withdrawnForwardMsgID). A receives the
// message once, B none. A lane that counted that duplicate delivered would leave A with nothing:
// its relay had already acknowledged the withdrawn frame.
func TestAMessageWithdrawnFromAHolderTheRoleReturnsToReachesItOncePastTheMark(t *testing.T) {
	t.Parallel()
	t.Run("a forward past the mark stored after another move reaches the current holder", lateForwardPastAMarkReachesTheCurrentHolder)
	rig := newCrashRig(t)
	const a, b, role, message = "ses_back_a", "ses_back_b", "back", "a message withdrawn from a holder the role returns to"
	previous := rig.relayed(a, answerDone)
	rig.claim(rig.mux, a, role)
	next := rig.relayed(b, answerDone)
	held, release, _ := laneForwardsOf(rig, message)
	relayCopying, marked := make(chan struct{}), make(chan struct{})
	var relayOnce, markedOnce, backOnce sync.Once
	letCopy := func() { markedOnce.Do(func() { close(marked) }) }
	t.Cleanup(letCopy)
	var claimedBack atomic.Int32
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{
		relayCopy: func(r string, _ uint64) error {
			if r == role {
				relayOnce.Do(func() { close(relayCopying) })
				<-marked
			}
			return nil
		},
		// The role goes back to A after the withdrawal read the claim naming B and before its mark
		// is published, once A's relay has read that claim too.
		withdrawPublish: func(r string) error {
			if r == role {
				backOnce.Do(func() {
					select {
					case <-relayCopying:
					case <-marked:
					}
					claimedBack.Store(int32(rig.claimThrough(rig.mux, a, role, "").Code))
				})
			}
			return nil
		},
	})

	item := rig.onLane(role, message)
	testwait.Receive(t, "the forward to "+a+" to reach the hold", held)
	rig.claim(rig.mux, b, role)
	rig.idle(rig.cfg(), role)
	rig.clock.advance(roles.ForwardFenceAge + listenerLaneForwardTimeout)
	release()
	waitFor(t, "the lane's withdrawal mark of the copy on "+a+"'s subject", func() bool {
		return withdrawalMarks(t, rig, role, item.EventID) == 1
	})
	letCopy()
	rig.cfg().roleForwards.settled(t)
	rig.idle(rig.cfg(), role)

	if code := claimedBack.Load(); code != 200 {
		t.Fatalf("%s's claim of %s back answered %d, want 200: the row moves nothing back", a, role, code)
	}
	heardOnceThroughHandover(t, rig, previous, a, role, "the role's holder "+a+", back with it", message, item.EventID)
	if got := framesOf(rig.throughHandover(next, b, role), message); len(got) != 0 {
		t.Fatalf("%s, which no longer holds the role, received the message %d times, want none", b, len(got))
	}
	if past := pastForwards(t, rig, contracts.LegacyAgentSubject(a)); past != 1 {
		t.Fatalf("%s's subject holds %d forwards past the withdrawn frame, want 1:\n%s", a, past, rig.harness.logs.String())
	}
}

// A message pinned to a holder whose session record is then gone, with the role handed back so no
// takeover copies the holder's copy, reaches that holder once when it comes back and claims the
// role. The message's forward to A stored a copy whose acknowledgement was lost, A handed the role
// back and its record was deleted; the next attempt finds A with no record, makes the forward once
// more, which the stream answers as the duplicate it is, withdraws that copy by its exact index
// fact (publishPromptWithdrawal), with no mark on the kept lane, and keeps the message for the
// role's next holder. A comes back and registers: its relay meets the frame's fact while no session
// holds the role, so it can recover the message for no one and gives the frame back with no
// delivery. A then claims the role, and the claim's handover walks the kept lane for A: its forward
// of the kept copy meets the withdrawn frame as a duplicate, finds its fact (forwardPastLateFrame,
// promptFrameWithdrawn), and forwards the frame past it, which the relay's own recovery of the
// frame meets as the same stored winner. A receives the message once, and its subject holds one
// forward past the withdrawn frame. A walk that counted that duplicate delivered, or a relay that
// acknowledged the withdrawn frame with no replacement, would leave A with nothing.
func TestAMessageWithdrawnFromAHolderWithNoRecordReachesItOnceWhenItComesBack(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	const a, role, message = "ses_norecord_a", "norecord", "a message withdrawn from a holder with no record"
	rig.gone(a)
	if recorder := rig.claimThrough(rig.away, a, role, lateForwardProcess); recorder.Code != http.StatusOK {
		t.Fatalf("%s claims %s: status %d %s; want 200", a, role, recorder.Code, recorder.Body.String())
	}
	proceed := make(chan struct{})
	var proceedOnce sync.Once
	letProceed := func() { proceedOnce.Do(func() { close(proceed) }) }
	t.Cleanup(letProceed)
	loseFirstAcknowledgementOf(rig, message, func() { <-proceed })

	item := rig.onLane(role, message)
	frame := rig.awaitStored(contracts.LegacyAgentSubject(a), item.EventID, "the first forward on "+a+"'s subject")
	releaseRoleThrough(t, rig.away, rig.harness.registry, a, role, lateForwardProcess)
	deleteSessionRecord(t, rig, a)
	letProceed()
	rig.cfg().roleForwards.settled(t)

	if facts, marks := promptWithdrawalFacts(t, rig, role, item.EventID), legacyWithdrawalMarks(t, rig, role, item.EventID); facts != 1 || marks != 0 {
		t.Fatalf("the no-record withdrawal left %d index facts and %d kept-lane marks of %s, want one fact and no mark:\n%s", facts, marks, item.EventID, rig.harness.logs.String())
	}
	if copies := keptCopiesOf(t, rig, role, item.EventID); copies != 1 {
		t.Fatalf("the kept lane holds %d copies of %s, want the one keep:\n%s", copies, item.EventID, rig.harness.logs.String())
	}
	back := comeBackToAPromptWithdrawal(t, rig, a, role, message, item.EventID)
	heardOnceThroughHandover(t, rig, back, a, role, a+", back with the role", message, item.EventID)
	awaitAcked(t, rig.consumers, a, frame.seq)
	if past := pastForwards(t, rig, contracts.LegacyAgentSubject(a)); past != 1 {
		t.Fatalf("%s's subject holds %d forwards past the withdrawn frame, want 1:\n%s", a, past, rig.harness.logs.String())
	}
}
