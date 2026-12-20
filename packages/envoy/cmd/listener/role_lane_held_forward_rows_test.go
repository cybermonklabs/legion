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
	return countStoredMatching(t, rig.harness.client, bus.KeptRoleSubject(role), func(stored bus.StoredMessage) bool {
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
	t.Run("a late unmarked frame on the claimed holder's subject reaches that holder under one event id", lateUnmarkedFrameReachesItsClaimedHolderUnderOneEventID)
	t.Run("a pinned retry that meets another writer's marked late frame reaches the holder once", pinnedRetryPastAnotherWritersMarkedLateFrameReachesItOnce)
	t.Run("a pinned retry that meets a frame the lane withdrew for a holder with no record reaches the holder once", pinnedRetryPastANoRecordMarkReachesItOnce)
	t.Run("a pinned retry that meets a marked late frame while the role is away reaches the holder once", pinnedRetryPastAMarkWhileTheRoleIsAwayReachesItOnce)
	t.Run("holder_gone_marked_duplicate", holderGoneMarkedDuplicateReachesTheNewHolderOnce)
	t.Run("a frame withdrawn while the role was away reaches the holder once past the mark when the role returns", frameWithdrawnWhileAwayReachesTheReturningHolderOnce)
	t.Run("a frame the holder's relay copied while away reaches the holder once when the role returns", frameCopiedWhileAwayReachesTheReturningHolderOnce)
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
	rig.clock.set(time.Now().Truncate(time.Millisecond))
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
	t.Run("F1-RETURN a late frame withdrawn on the default kept lane is not relayed to the holder the role returns to", func(t *testing.T) {
		lateFrameWithdrawnFromTheReturningHolderReachesItOnce(t, 0)
	})
	t.Run("F1-RETURN a late frame withdrawn on a timed kept lane is not relayed to the holder the role returns to", func(t *testing.T) {
		lateFrameWithdrawnFromTheReturningHolderReachesItOnce(t, 30*time.Minute)
	})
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

// A frame of a message with a keep time, which a mark for a holder with no session record
// withdrew, reaches its holder once past that mark. The frame carries a three-hour keep's headers,
// as the publish route's forward of a send that asks for a keep time does, so its mark stands on
// that keep time's lane (publishWithdrawalMark), not on the role's default lane. The holder
// claimed through the machine whose listener is gone, so no relay reads its subject until its
// process registers here. The lane's first forward meets the frame and its acknowledgement is
// lost, so the message is pinned to the holder and the retry meets the same frame. The frame is
// stored late, since a prompt frame's withdrawal is its index fact, which no keep time moves: the
// retry's duplicate check publishes its takeover copy on the frame's keep-time lane
// (lateFrameWithdrawn), meets the mark and forwards past the frame, and the holder's relay reads
// that lane too (relayFrameWithdrawn) and does not send the withdrawn frame. A read of the default
// lane alone finds no mark: the relay sends the frame its mark withdrew.
func TestAFrameWithdrawnOnItsKeepTimesLaneReachesItsHolderOncePastTheMark(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	const h, b, role, message = "ses_timed_mark_holder", "ses_timed_mark_other", "timedmark", "a pinned retry meeting a frame withdrawn on its keep time's lane"
	rig.gone(h)
	claimAway(t, rig, h, role)
	other := rig.relayed(b, answerDone)
	item := newEnvelope("agent", contracts.RoleTopicPrefix+role, message)
	keep := bus.KeepFor(3*time.Hour, item.DedupeKey)
	earlier := storeEarlierFrame(t, rig, h, item, true, keep)
	markEarlierFrame(t, rig, role, h, item, earlier)
	timed := keptLane{role: role, keepFor: keep.For}
	if onTimed, onDefault := withdrawalMarksOn(t, rig, timed, item.EventID), withdrawalMarks(t, rig, role, item.EventID); onTimed != 1 || onDefault != 0 {
		t.Fatalf("%s holds %d withdrawal marks of %s and the default lane %d, want the frame's one mark on its keep time's lane", timed.subject(), onTimed, item.EventID, onDefault)
	}
	held, release, _ := laneForwardsOf(rig, message)
	loseFirstAcknowledgementOf(rig, message, nil)

	sendOnLane(t, rig, item)
	testwait.Receive(t, "the lane's first forward to "+h+" to reach the hold", held)
	release()
	rig.cfg().roleForwards.settled(t)

	if past := pastForwards(t, rig, contracts.LegacyAgentSubject(h)); past != 1 {
		t.Errorf("%s's subject holds %d forwards past the withdrawn frame, want 1: the retry reads the frame as withdrawn and forwards past it", h, past)
	}
	requireOneDeliveryPastTheFrame(t, rig, h, role, message, item, earlier, other, b)
}

// A frame another writer stored with a keep time under the lane's own forward id, which the lane
// then withdraws for a holder with no session record, is marked on that keep time's lane, where
// every reader of the frame looks for its mark (withdrawalMarkAfter), and the holder receives the
// message once when it comes back. The frame carries a three-hour keep's headers, as the publish
// route's forward of a send that asks for a keep time does. The lane's first forward meets it and
// its acknowledgement is lost; A hands the role back and its record is deleted; the next attempt
// finds A with no record, makes the forward once more, which the stream answers as the duplicate
// of that frame, withdraws the frame (judgeStoredCopy) and keeps the message for the role's next
// holder. A comes back and registers: its relay copies the frame to its keep time's lane, which the
// stream answers as the mark's duplicate, so A receives nothing of it. A then claims the role, and
// the claim's walk forwards the kept copy, which meets the withdrawn frame, finds its mark
// (noRecordWithdrawal) and forwards past it. A mark on the default lane, where the lane's own
// forwards, which carry no keep time, have theirs, is one no reader of this frame finds: the walk
// counts the duplicate delivered, and A receives nothing.
func TestAFrameTheLaneWithdrawsForAHolderWithNoRecordIsMarkedOnItsKeepTimesLane(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	const a, role, message = "ses_timed_norecord_a", "timednorecord", "a frame with a keep time withdrawn from a holder with no record"
	rig.gone(a)
	claimAway(t, rig, a, role)
	item := newEnvelope("agent", contracts.RoleTopicPrefix+role, message)
	keep := bus.KeepFor(3*time.Hour, item.DedupeKey)
	earlier := storeEarlierFrame(t, rig, a, item, true, keep)
	met, proceed := make(chan struct{}), make(chan struct{})
	var proceedOnce sync.Once
	letProceed := func() { proceedOnce.Do(func() { close(proceed) }) }
	t.Cleanup(letProceed)
	loseFirstAcknowledgementOf(rig, message, func() {
		close(met)
		<-proceed
	})

	sendOnLane(t, rig, item)
	testwait.Receive(t, "the lane's first forward to "+a+" to meet the earlier frame", met)
	releaseRoleThrough(t, rig.away, rig.harness.registry, a, role, lateForwardProcess)
	deleteSessionRecord(t, rig, a)
	letProceed()
	rig.cfg().roleForwards.settled(t)

	timed := keptLane{role: role, keepFor: keep.For}
	if onTimed, onDefault := withdrawalMarksOn(t, rig, timed, item.EventID), withdrawalMarks(t, rig, role, item.EventID); onTimed != 1 || onDefault != 0 {
		t.Errorf("%s holds %d withdrawal marks of %s and the default lane %d, want the frame's one mark on its keep time's lane", timed.subject(), onTimed, item.EventID, onDefault)
	}
	if copies := keptCopiesOf(t, rig, role, item.EventID); copies != 1 {
		t.Fatalf("the default kept lane holds %d copies of %s, want the one keep:\n%s", copies, item.EventID, rig.harness.logs.String())
	}
	back := comeBack(t, rig, a, role, message, earlier, true)
	heardOnceThroughHandover(t, rig, back, a, role, a+", back with the role", message, item.EventID)
}

// The held lane's rows, H1 to H6, are subtests of
// TestAHeldForwardWhoseFormerHoldersRelayCopiedItEndsForwardedOnce. Each runs through the
// listener's lane, its relay and a holder's session consumer, then reads the frames of the
// message on the holder's agent subject back from the stream (deliverableFrames).

// storeEarlierFrame stores on holder's agent subject the frame of item that the lane's own forward
// to holder stores, under that forward's message id and with keep's headers, as another writer of
// the message leaves it there before the lane meets it, and returns its sequence. late has the
// listener read it as stored lateFrameAge after its issued_at (crashRig.storedAt).
func storeEarlierFrame(t *testing.T, rig *crashRig, holder string, item contracts.Envelope, late bool, keep bus.Keep) uint64 {
	t.Helper()
	forward := roleForward{item: item, sessionID: holder}
	subject := contracts.LegacyAgentSubject(holder)
	earlier, err := rig.harness.client.PublishStoredAckKeptFor(rig.ctx, subject, forward.forwarded(), forward.msgID(subject), keep)
	if err != nil || earlier.Duplicate {
		t.Fatalf("store the earlier frame on %s: %+v, %v", subject, earlier, err)
	}
	if late {
		rig.storeOffsets.Store(earlier.Sequence, time.Duration(lateFrameAge))
	}
	return earlier.Sequence
}

// markEarlierFrame withdraws the frame of item stored at seq on holder's agent subject, as the
// role lane withdraws a pinned copy once role's claim names another session or none
// (withdrawPinnedCopy): a late frame by its mark on role's kept lane, a prompt frame by its exact
// index fact. It fails t unless the withdrawal stands.
func markEarlierFrame(t *testing.T, rig *crashRig, role, holder string, item contracts.Envelope, seq uint64) {
	t.Helper()
	forward := roleForward{item: item, sessionID: holder}
	stored, err := readStoredFrame(rig.ctx, rig.cfg().client, rig.cfg().takeoverFaults, contracts.LegacyAgentSubject(holder), forward.forwarded(), seq)
	if err != nil {
		t.Fatalf("read back the frame at seq %d on %s's subject: %v", seq, holder, err)
	}
	withdrawn, err := withdrawPinnedCopy(rig.ctx, rig.cfg(), role, stored)
	if err != nil || !withdrawn {
		t.Fatalf("withdraw the frame at seq %d on %s's subject: withdrawn %t, %v", seq, holder, withdrawn, err)
	}
}

// sendOnLane publishes item on its role's lane over core NATS, as a session does.
func sendOnLane(t *testing.T, rig *crashRig, item contracts.Envelope) {
	t.Helper()
	if err := rig.lane.Publish(item.Topic, marshalListenerEnvelope(t, item)); err != nil {
		t.Fatalf("publish the message on the role lane: %v", err)
	}
	if err := rig.lane.Flush(); err != nil {
		t.Fatalf("flush the role lane's publish: %v", err)
	}
}

// claimAway is holder's claim of role through the routes of the machine whose listener is gone,
// under the process instance a row hands a role back with (lateForwardProcess).
func claimAway(t *testing.T, rig *crashRig, holder, role string) {
	t.Helper()
	if recorder := rig.claimThrough(rig.away, holder, role, lateForwardProcess); recorder.Code != http.StatusOK {
		t.Fatalf("%s claims %s: status %d %s; want 200", holder, role, recorder.Code, recorder.Body.String())
	}
}

// framesAt is each frame of got as its stream sequence and event id.
func framesAt(got []relayedFrame) []string {
	shown := make([]string, len(got))
	for i, frame := range got {
		shown[i] = fmt.Sprintf("seq %d event %s", frame.seq, frame.item.EventID)
	}
	return shown
}

// deliverableFrames is how many frames of eventID the stream holds on sessionID's agent subject
// that a session consumer may still relay: every one but a frame a withdrawal mark on one of role's
// kept lanes withdrew, a prompt frame whose exact index fact stands (withdrawalIndexSubject), and a
// frame sessionID's relay consumed without relaying it once it had copied it to such a lane
// (sessionRelays.takeOverFrame), which leaves the copy under the frame's arbitration id
// (takenFrameMsgID) and the frame at or below the consumer's acknowledgement floor. A frame a
// relay sent is acknowledged too, so a frame is read as consumed only where its copy stands. The
// mark and the copy of a frame with a keep time stand on that keep time's lane.
func deliverableFrames(t *testing.T, rig *crashRig, sessionID, role, eventID string) int {
	t.Helper()
	info, err := rig.consumers.Info(rig.ctx, sessionID)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", sessionID, err)
	}
	floor := info.AckFloor.Stream
	marked := map[string]bool{}
	for _, lanes := range []string{bus.KeptRoleSubject(role), bus.KeptRoleForSubjects(role)} {
		countStoredMatching(t, rig.harness.client, lanes, func(stored bus.StoredMessage) bool {
			if frame, err := readRoleFrame(stored.Data); err == nil {
				marked[stored.MsgID] = isWithdrawnFrame(frame.envelope().DedupeKey, stored.MsgID, role)
			}
			return false
		})
	}
	withdrawnByFact := func(seq uint64) bool {
		subject, err := withdrawalIndexSubject(role, seq)
		if err != nil {
			return false
		}
		stored, found, err := rig.harness.client.ExactStoredMessage(rig.ctx, subject)
		if err != nil || !found {
			return false
		}
		fact, err := decodeWithdrawalRecord(stored)
		return err == nil && fact.EventID == eventID
	}
	deliverable := 0
	for _, stored := range copiesOn(rig, sessionID, eventID) {
		mark, copied := marked[takenFrameMsgID(frameForwardKey(stored.item.DedupeKey), role, stored.seq)]
		switch {
		case copied && mark:
		case copied && stored.seq <= floor:
		case withdrawnByFact(stored.seq):
		default:
			deliverable++
		}
	}
	return deliverable
}

// requireOneDeliveryPastTheFrame is the end of a row whose holder's subject holds a frame of the
// message a mark withdrew, at withdrawn: holder's process registers through this listener, whose
// relay reads holder's consumer from where it stands, and receives the message exactly once,
// under item's event id and never as the withdrawn frame; other, a session that does not hold
// role, receives nothing; and holder's subject holds one deliverable frame of the message.
func requireOneDeliveryPastTheFrame(t *testing.T, rig *crashRig, holder, role, message string, item contracts.Envelope, withdrawn uint64, other *sessionStandIn, otherSession string) {
	t.Helper()
	back := startSessionStandIn(t, rig.url, holder, answerDone)
	rig.register(rig.mux, holder, "epoch-2")
	got := framesOf(rig.throughHandover(back, holder, role), message)
	if len(got) != 1 || got[0].item.EventID != item.EventID || got[0].seq == withdrawn {
		t.Errorf("%s received the message as %v, want exactly one delivery, under %s and not the withdrawn frame at seq %d", holder, framesAt(got), item.EventID, withdrawn)
	}
	if relayed := framesOf(rig.throughHandover(other, otherSession, role), message); len(relayed) != 0 {
		t.Errorf("%s, which does not hold the role, received the message as %v, want never", otherSession, framesAt(relayed))
	}
	if deliverable := deliverableFrames(t, rig, holder, role, item.EventID); deliverable != 1 {
		t.Errorf("%s's subject holds %d deliverable frames of %s, want one: the forward past the withdrawn frame", holder, deliverable, item.EventID)
	}
}

// H1. A late frame of a message that no mark withdrew, on the subject of the session the role's
// claim names, is R5's known limit: that session can receive the message a second time, under the
// same event id. The frame was stored under the lane's own forward id before the lane met the
// message, as another writer of it leaves it, and the listener reads it as stored late
// (crashRig.storedAt). The holder is relayed here and holds the role throughout. The lane's first
// forward meets that frame as a duplicate, whose late judgement (lateFrameWithdrawn) stores the
// frame's takeover copy on the role's kept lane, which the walk forwards to the holder, while the
// holder's relay relays the frame. The holder receives the message at least once and at most
// twice, each time under the frame's event id; its subject holds the frame and at most one kept
// copy's forward; and no relay delivers it to a session that does not hold the role.
func lateUnmarkedFrameReachesItsClaimedHolderUnderOneEventID(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	const h, b, role, message = "ses_h1_holder", "ses_h1_other", "h1", "a late earlier frame no mark withdrew"
	standIn := rig.relayed(h, answerDone)
	rig.claim(rig.mux, h, role)
	other := rig.relayed(b, answerDone)
	rig.idle(rig.cfg(), role)
	item := newEnvelope("agent", contracts.RoleTopicPrefix+role, message)
	earlier := storeEarlierFrame(t, rig, h, item, true, bus.Keep{})
	held, release, _ := laneForwardsOf(rig, message)

	sendOnLane(t, rig, item)
	testwait.Receive(t, "the lane's forward to "+h+" to reach the hold", held)
	release()
	rig.cfg().roleForwards.settled(t)

	got := framesOf(rig.throughHandover(standIn, h, role), message)
	if len(got) < 1 || len(got) > 2 {
		t.Errorf("%s received the message as %v, want at least once and at most twice", h, framesAt(got))
	}
	for _, frame := range got {
		if frame.item.EventID != item.EventID {
			t.Errorf("%s received the message as %v, want every delivery under the frame's event id %s", h, framesAt(got), item.EventID)
			break
		}
	}
	var frames, keptForwards []uint64
	for _, stored := range rig.stored(contracts.LegacyAgentSubject(h)) {
		switch {
		case stored.item.PayloadSummary != message:
		case stored.item.KeptAt != nil:
			keptForwards = append(keptForwards, stored.seq)
		default:
			frames = append(frames, stored.seq)
		}
	}
	if len(frames) != 1 || frames[0] != earlier || len(keptForwards) > 1 {
		t.Errorf("%s's subject holds the message's frames at %v and kept copies' forwards at %v, want the earlier frame at seq %d and at most one kept copy's forward", h, frames, keptForwards, earlier)
	}
	if relayed := framesOf(rig.throughHandover(other, b, role), message); len(relayed) != 0 {
		t.Errorf("%s, which does not hold the role, received the message as %v, want never", b, framesAt(relayed))
	}
}

// H2. A pinned retry whose duplicate names another writer's late frame of the message, which that
// writer's mark withdrew, forwards past the frame (forwardPastLateFrame) while the role's claim
// names the holder. The holder claimed through the machine whose listener is gone, so no relay
// reads its subject until its process registers here. The frame and its mark stand before the
// lane takes the message; the lane's first forward meets the frame and its acknowledgement is
// lost, so the message is pinned to the holder and the retry meets the same frame. A retry that
// counted the duplicate delivered would leave the holder nothing, since its relay acknowledges the
// withdrawn frame with no delivery.
func pinnedRetryPastAnotherWritersMarkedLateFrameReachesItOnce(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	const h, b, role, message = "ses_h2_holder", "ses_h2_other", "h2", "a pinned retry meeting another writer's marked late frame"
	rig.gone(h)
	claimAway(t, rig, h, role)
	other := rig.relayed(b, answerDone)
	item := newEnvelope("agent", contracts.RoleTopicPrefix+role, message)
	earlier := storeEarlierFrame(t, rig, h, item, true, bus.Keep{})
	markEarlierFrame(t, rig, role, h, item, earlier)
	held, release, _ := laneForwardsOf(rig, message)
	loseFirstAcknowledgementOf(rig, message, nil)

	sendOnLane(t, rig, item)
	testwait.Receive(t, "the lane's first forward to "+h+" to reach the hold", held)
	release()
	rig.cfg().roleForwards.settled(t)

	requireOneDeliveryPastTheFrame(t, rig, h, role, message, item, earlier, other, b)
}

// H3. As H2, with a frame that was not stored late, withdrawn by the role lane's mark for a holder
// with no session record (publishWithdrawalMark), which the retry's duplicate check reads on the
// kept lane (noRecordWithdrawal).
func pinnedRetryPastANoRecordMarkReachesItOnce(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	const h, b, role, message = "ses_h3_holder", "ses_h3_other", "h3", "a pinned retry meeting a frame withdrawn for a holder with no record"
	rig.gone(h)
	claimAway(t, rig, h, role)
	other := rig.relayed(b, answerDone)
	item := newEnvelope("agent", contracts.RoleTopicPrefix+role, message)
	earlier := storeEarlierFrame(t, rig, h, item, false, bus.Keep{})
	markEarlierFrame(t, rig, role, h, item, earlier)
	held, release, _ := laneForwardsOf(rig, message)
	loseFirstAcknowledgementOf(rig, message, nil)

	sendOnLane(t, rig, item)
	testwait.Receive(t, "the lane's first forward to "+h+" to reach the hold", held)
	release()
	rig.cfg().roleForwards.settled(t)

	requireOneDeliveryPastTheFrame(t, rig, h, role, message, item, earlier, other, b)
}

// H4. As H2, with the role moved to another session before the retry's judgement, and back to the
// holder before the holder's relay reads the frame: the retry, held at its start while the role
// moves, makes the duplicate check whoever the claim names, so it forwards past the frame to the
// holder it is pinned to. The holder receives the message once, and the session that held the role
// meanwhile receives nothing.
func pinnedRetryPastAMarkWhileTheRoleIsAwayReachesItOnce(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	const h, b, role, message = "ses_h4_holder", "ses_h4_other", "h4", "a pinned retry meeting a marked late frame while the role is away"
	rig.gone(h)
	claimAway(t, rig, h, role)
	other := rig.relayed(b, answerDone)
	item := newEnvelope("agent", contracts.RoleTopicPrefix+role, message)
	earlier := storeEarlierFrame(t, rig, h, item, true, bus.Keep{})
	markEarlierFrame(t, rig, role, h, item, earlier)
	var forwards atomic.Int32
	retried, release := rig.holdForwardOf(func(forward contracts.Envelope) bool {
		return forward.PayloadSummary == message && forward.KeptAt == nil && forwards.Add(1) == 2
	})
	loseFirstAcknowledgementOf(rig, message, nil)

	sendOnLane(t, rig, item)
	testwait.Receive(t, "the lane's retry to "+h+" to reach the hold", retried)
	rig.claim(rig.mux, b, role)
	rig.idle(rig.cfg(), role)
	release()
	rig.cfg().roleForwards.settled(t)
	claimAway(t, rig, h, role)
	rig.idle(rig.cfg(), role)

	requireOneDeliveryPastTheFrame(t, rig, h, role, message, item, earlier, other, b)
}

// As H2, with the holder's session record gone before the retry and another session holding the
// role. The lane's first forward to A meets another writer's late frame of the message, which that
// writer's mark withdrew, and its acknowledgement is lost; A's record is then deleted and B claims
// the role through the claim route with its handover stopped (skipClaimHandover), so B's takeover
// record of A stands unfinished until the retry has settled. The retry finds A with no record and
// makes the forward once more (settleBeforeTheDrop), whose duplicate names the marked frame. A
// takeover copies nothing of a frame whose mark stands (takenRoleFrameOutcome), so the retry
// forwards past the frame on A's subject, and the record's next pass copies that forward to the
// kept lane, whose handover reaches B. A retry that counted the duplicate delivered because the
// record stands would leave B nothing.
func holderGoneMarkedDuplicateReachesTheNewHolderOnce(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	const a, b, role, message = "ses_gone_dup_a", "ses_gone_dup_b", "gonedup", "a pinned retry meeting a marked late frame of a holder with no record"
	rig.gone(a)
	claimAway(t, rig, a, role)
	next := rig.relayed(b, answerDone)
	item := newEnvelope("agent", contracts.RoleTopicPrefix+role, message)
	earlier := storeEarlierFrame(t, rig, a, item, true, bus.Keep{})
	markEarlierFrame(t, rig, role, a, item, earlier)
	met, proceed := make(chan struct{}), make(chan struct{})
	letProceed := sync.OnceFunc(func() { close(proceed) })
	t.Cleanup(letProceed)
	loseFirstAcknowledgementOf(rig, message, func() {
		close(met)
		<-proceed
	})
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{skipClaimHandover: func(r string) bool { return r == role }})

	sendOnLane(t, rig, item)
	testwait.Receive(t, "the lane's first forward to "+a+" to meet the marked frame", met)
	deleteSessionRecord(t, rig, a)
	rig.claim(rig.mux, b, role)
	if record := rig.onlyRecord(role, a); record.Previous != a || record.Finished {
		t.Fatalf("%s's takeover record of %s is %+v before the retry, want an unfinished record from %s", b, role, record, a)
	}
	letProceed()
	rig.cfg().roleForwards.settled(t)
	if record := rig.onlyRecord(role, a); record.Finished {
		t.Fatalf("%s's takeover record of %s finished before its first pass: %+v", b, role, record)
	}
	rig.sweep(rig.cfg(), role)

	heardOnceThroughHandover(t, rig, next, b, role, "the role's holder "+b, message, item.EventID)
	if deliverable := deliverableFrames(t, rig, b, role, item.EventID); deliverable != 1 {
		t.Errorf("%s's subject holds %d deliverable frames of %s, want one", b, deliverable, item.EventID)
	}
}

// H5. A frame the lane withdrew while the role was away reaches the holder once past its mark when
// the role returns. The lane's first forward to the holder waited inside the listener while
// another session claimed the role and the lane's clock passed the fence and the forward's wait,
// and the stream stored it late on the holder's subject; the lane withdraws it, since the claim
// names the other session (withdrawLateForward), and the holder claims the role back just before
// the mark is published. The resolution after the withdrawal names the holder, whose forward
// meets the withdrawn frame and forwards past it. The holder's relay reads its subject only once
// the role is back, so it meets the withdrawn frame under a claim that names its own session.
func frameWithdrawnWhileAwayReachesTheReturningHolderOnce(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	const h, b, role, message = "ses_h5_holder", "ses_h5_other", "h5", "a frame withdrawn while the role was away"
	rig.gone(h)
	claimAway(t, rig, h, role)
	other := rig.relayed(b, answerDone)
	held, release, _ := laneForwardsOf(rig, message)
	var back sync.Once
	var claimedBack atomic.Int32
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{withdrawPublish: func(r string) error {
		if r == role {
			back.Do(func() { claimedBack.Store(int32(rig.claimThrough(rig.away, h, role, lateForwardProcess).Code)) })
		}
		return nil
	}})

	item := rig.onLane(role, message)
	testwait.Receive(t, "the lane's first forward to "+h+" to reach the hold", held)
	rig.claim(rig.mux, b, role)
	rig.idle(rig.cfg(), role)
	rig.clock.advance(roles.ForwardFenceAge + listenerLaneForwardTimeout)
	release()
	rig.cfg().roleForwards.settled(t)
	rig.idle(rig.cfg(), role)
	if code := claimedBack.Load(); code != http.StatusOK {
		t.Fatalf("%s's claim of %s back before the withdrawal mark answered %d, want 200", h, role, code)
	}

	requireOneDeliveryPastTheFrame(t, rig, h, role, message, item, rig.seqOn(contracts.LegacyAgentSubject(h), item.EventID), other, b)
}

// H6. A frame the holder's relay copied to the role's kept lane while no session held the role,
// and acknowledged, reaches the holder once through the kept copy when the holder claims the role
// back: the claim's walk forwards the copy to the holder's subject, and its relay relays that
// forward and never sends the frame it consumed again. The holder's process then registers again,
// as a session that restarted does, and its relay starts again at its consumer's acknowledgement
// floor, past the consumed frame.
func frameCopiedWhileAwayReachesTheReturningHolderOnce(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	const h, b, role, message = "ses_h6_holder", "ses_h6_other", "h6", "a frame the holder's relay copied while away"
	standIn := rig.relayed(h, answerDone)
	if recorder := rig.claimThrough(rig.mux, h, role, lateForwardProcess); recorder.Code != http.StatusOK {
		t.Fatalf("%s claims %s: status %d %s; want 200", h, role, recorder.Code, recorder.Body.String())
	}
	other := rig.relayed(b, answerDone)
	rig.release(h, role, lateForwardProcess)
	rig.idle(rig.cfg(), role)
	item := newEnvelope("agent", contracts.RoleTopicPrefix+role, message)
	earlier := storeEarlierFrame(t, rig, h, item, false, bus.Keep{})
	waitFor(t, h+"'s relay to copy the frame to the role's kept lane", func() bool {
		return keptCopiesOf(t, rig, role, item.EventID) == 1
	})
	awaitAcked(t, rig.consumers, h, earlier)
	rig.idle(rig.cfg(), role)

	rig.claim(rig.mux, h, role)
	rig.idle(rig.cfg(), role)
	var walked []uint64
	for _, stored := range copiesOn(rig, h, item.EventID) {
		if stored.item.KeptAt != nil {
			walked = append(walked, stored.seq)
		}
	}
	if len(walked) != 1 {
		t.Fatalf("%s's subject holds kept copies' forwards of %s at %v, want the walk's one", h, item.EventID, walked)
	}
	awaitAcked(t, rig.consumers, h, walked[0])
	rig.register(rig.mux, h, "epoch-2")

	got := framesOf(rig.throughHandover(standIn, h, role), message)
	if len(got) != 1 || got[0].item.EventID != item.EventID || got[0].seq != walked[0] {
		t.Errorf("%s received the message as %v, want exactly one delivery, the walk's forward at seq %d, and never the consumed frame at seq %d", h, framesAt(got), walked[0], earlier)
	}
	if relayed := framesOf(rig.throughHandover(other, b, role), message); len(relayed) != 0 {
		t.Errorf("%s, which does not hold the role, received the message as %v, want never", b, framesAt(relayed))
	}
	if deliverable := deliverableFrames(t, rig, h, role, item.EventID); deliverable != 1 {
		t.Errorf("%s's subject holds %d deliverable frames of %s, want one: the walk's forward of the kept copy", h, deliverable, item.EventID)
	}
}
