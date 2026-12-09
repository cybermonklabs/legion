package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The line and the counter a walk's expiry notice writes, by the text and the harness's series
// name for the listener's envoy_role_kept_expiry_notices_total, so a test reads what an operator
// reads.
const (
	expiryNoticeLine          = "listener told Dispatch a kept role message ended"
	expiryNoticesStored       = `test_role_kept_expiry_notices{result="stored"}`
	expiryNoticeDispatchLabel = "dispatch_outbox"
)

// storedNotice is one expiry notice as the stream holds it: the stored message and its body.
type storedNotice struct {
	stored bus.StoredMessage
	notice bus.KeptCopyExpiry
}

// expiryNotices is every expiry notice the stream holds for role, in stream order.
func (r *hourRig) expiryNotices(role string) []storedNotice {
	r.t.Helper()
	var found []storedNotice
	for _, stored := range r.stored(bus.KeptExpiredSubject(role)) {
		held := storedNotice{stored: stored}
		if err := json.Unmarshal(stored.Data, &held.notice); err != nil {
			r.t.Fatalf("decode the expiry notice stored at %d: %v", stored.Sequence, err)
		}
		found = append(found, held)
	}
	return found
}

// waitReported waits until both listeners' logs hold n lines named name for role, where that line
// is the last write of a walk's report of a copy it ended or forwarded. Each report comes after
// the walk's cursor write for the copy (waitPassed):
//   - a copy ended with a publish: the claim, the publish, the confirm, then the report
//     (endKeptCopyWithPublish, reportKeptCopyEnd): the copy's own drop report, the publish's count,
//     and last the publish's line - the notice's (expiryNoticeLine), the dead letter's
//     (hourDeadLetterLine), or the refusal's (hourRefusedLine);
//   - a dead letter refused before its publish: the cursor write, then that same report;
//   - a copy ended with no publish: the cursor write, then its count and last its line
//     (hourDropLine, hourUndecodableLine);
//   - a copy forwarded: the claim, the forward, the confirm, then the forward's report
//     (finishRoleForward): the delivered count and last the forward's line (hourForwardLine).
//
// A pass of the sweeps (hourRig.sweep) returns after these writes, and the lines are there once it
// has. A handover a route starts runs on after the call that started it, and a holder can take a
// forward before its report, so a row that reads a report's counts or lines after such a handover
// waits here first.
func (r *hourRig) waitReported(role, name string, n int) {
	r.t.Helper()
	testwait.Until(r.t, fmt.Sprintf("%d lines %q for role %s", n, name, role), func() (int, bool) {
		lines := len(r.lines(name, map[string]any{"role": role}))
		return lines, lines >= n
	})
}

// keepAttempt writes item to role's kept lane as Dispatch's outbox writes the copy it keeps for
// the attempt'th time, under bus.KeptAttemptMsgID, and returns the copy the stream holds.
func (r *hourRig) keepAttempt(role string, item contracts.Envelope, attempt int) laneCopy {
	r.t.Helper()
	if err := r.client().PublishStoredAs(r.ctx, bus.KeptRoleSubject(role), item, bus.KeptAttemptMsgID(item.DedupeKey, role, attempt)); err != nil {
		r.t.Fatalf("write attempt %d of event %s to role %s's kept lane: %v", attempt, item.EventID, role, err)
	}
	return r.copyOf(role, item.EventID)
}

// assertNoticeOf fails unless notice is the expiry notice of held, kept for the attempt'th time
// on role's kept lane and dropped by a walk between droppedAfter and droppedBy.
func assertNoticeOf(t *testing.T, notice storedNotice, role string, held laneCopy, attempt int, droppedAfter, droppedBy time.Time) {
	t.Helper()
	got := notice.notice
	if got.EventID != held.item.EventID || got.SourceEventID != held.item.SourceEventID || got.Role != role ||
		got.Attempt != attempt || got.DedupeKey != held.item.DedupeKey || got.Sequence != held.sequence {
		t.Fatalf("the expiry notice is %+v, want event %s (source event %s) on role %s, attempt %d, key %s, copy %d",
			got, held.item.EventID, held.item.SourceEventID, role, attempt, held.item.DedupeKey, held.sequence)
	}
	if got.KeptAt != held.stored.UnixMilli() {
		t.Fatalf("the expiry notice says the copy was kept at %d, want the stream's store time %d", got.KeptAt, held.stored.UnixMilli())
	}
	if dropped := time.UnixMilli(got.DroppedAt); dropped.Before(droppedAfter.Truncate(time.Millisecond)) || dropped.After(droppedBy) {
		t.Fatalf("the expiry notice says the copy was dropped at %s, want between %s and %s", dropped, droppedAfter, droppedBy)
	}
	if want := "envoy.kept-expired." + role + "." + strconv.FormatUint(held.sequence, 10); notice.stored.MsgID != want {
		t.Fatalf("the expiry notice is stored under message id %q, want %q", notice.stored.MsgID, want)
	}
}

// A copy Dispatch's outbox kept on a role's kept lane, and whose hour ends with no session taking
// it, is told to Dispatch: the walk that drops it stores one expiry notice on the role's expiry
// subject, naming the event, the role, the copy's own attempt as the message id it was kept under
// says it, its key and its stream sequence, and when it was kept and dropped, under a message id
// of that copy's alone, so the two listeners that both walk the lane store one notice. It gets no
// dead letter: the person or session behind a Dispatch event sent no Envoy message. At legion main
// the walk drops the copy and tells nobody.
func TestAnOutboxCopyWhoseHourEndsIsToldToDispatch(t *testing.T) {
	t.Parallel()
	t.Run("a each outbox copy dropped at the end of its hour stores one expiry notice naming its event, its role and its attempt", func(t *testing.T) {
		t.Parallel()
		rig := newHourRig(t)
		const role = "hour-outbox-told"
		first := rig.keep(role, outboxCopy(role, "ses_outbox_told_sender", "a Dispatch event routed to the role"))
		again := rig.keepAttempt(role, outboxCopy(role, "ses_outbox_told_sender", "a Dispatch event kept again"), 2)
		listened := rig.keep(role, listenerCopy(role, "ses_listener_told_sender", "a publish the listener kept"))
		rig.holdClock(first.stored)
		// Both listeners walk the lane together each time, so their walks race for its cursor and,
		// once the clock is past the copies' hour, take each other's claims over.
		rig.driveClocks()
		rig.sweepTogether()
		if notices := rig.expiryNotices(role); len(notices) != 0 {
			t.Fatalf("inside the copies' hour the stream holds expiry notices %+v, want none", notices)
		}

		droppedAfter := listened.stored.Add(time.Hour)
		droppedBy := droppedAfter.Add(time.Minute)
		rig.holdClock(droppedBy)
		rig.sweepTogether()
		rig.waitPassed(role, listened.sequence)
		rig.waitDeadLetter(listened)
		rig.waitReported(role, expiryNoticeLine, 2)
		rig.sweepTogether()

		notices := rig.expiryNotices(role)
		if len(notices) != 2 {
			t.Fatalf("the stream holds %d expiry notices for role %s, want one for each of the outbox's two copies and none for the listener's: %+v",
				len(notices), role, notices)
		}
		assertNoticeOf(t, notices[0], role, first, 1, droppedAfter, droppedBy)
		assertNoticeOf(t, notices[1], role, again, 2, droppedAfter, droppedBy)
		if stored := rig.count(expiryNoticesStored); stored != 2 {
			t.Fatalf("envoy_role_kept_expiry_notices_total counts %d stored, want two", stored)
		}
		for _, held := range []laneCopy{first, again} {
			lines := rig.lines(expiryNoticeLine, map[string]any{"role": role, "event_id": held.item.EventID})
			if len(lines) != 1 || lines[0]["kept_by"] != expiryNoticeDispatchLabel {
				t.Fatalf("the notice lines of event %s are %v, want one naming kept_by %s", held.item.EventID, lines, expiryNoticeDispatchLabel)
			}
			if letters := rig.deadLetters(held.item.SourceSession, held.item.EventID); len(letters) != 0 {
				t.Fatalf("event %s's sender was sent dead letters %+v, want none", held.item.EventID, letters)
			}
		}
		if drops := rig.count(hourExpiredOutbox); drops != 2 {
			t.Fatalf("%s is %d, want the two outbox copies", hourExpiredOutbox, drops)
		}
	})

	t.Run("b an outbox copy no walk reached until its hour had ended more than an hour before is told to Dispatch all the same", func(t *testing.T) {
		t.Parallel()
		rig := newHourRig(t)
		const role = "hour-outbox-stale"
		held := rig.keep(role, outboxCopy(role, "ses_outbox_stale_sender", "a Dispatch event nobody walked"))
		rig.holdClock(held.stored)
		// The clock moves 3 h on below, so every claim reads older than bus.KeptRoleClaimWindow to
		// the listeners the moment it is written: the second listener's walk could take over the
		// first walk's claim while that walk's publish is in flight, judge the copy claimed and so
		// not stale, and the first walk's confirm would then lose to the moved cursor and report
		// nothing. The second listener's guard is held for the whole row, so its passes pass the
		// lane over and one walk judges the copy, as rows (h) and (n) of
		// TestAKeptRoleCopyIsForwardedOrReturned hold one.
		release, taken := rig.listeners[1].cfg.roleKeepDrains.hold(context.Background(), role)
		if !taken {
			t.Fatalf("take role %s's handover guard on the second listener", role)
		}
		defer release()
		before := rig.now()
		rig.holdClock(before.Add(3 * time.Hour))
		rig.sweep()
		rig.waitPassed(role, held.sequence)
		rig.waitReported(role, expiryNoticeLine, 1)
		rig.sweep()
		notices := rig.expiryNotices(role)
		if len(notices) != 1 {
			t.Fatalf("the stream holds %d expiry notices for the stale copy, want one: %+v", len(notices), notices)
		}
		assertNoticeOf(t, notices[0], role, held, 1, before.Add(3*time.Hour), rig.now())
		if drops := rig.count(`test_role_kept_expired{kept_by="dispatch_outbox",stale="true"}`); drops != 1 {
			t.Fatalf("the stale outbox copy's drop is counted %d times, want once as stale", drops)
		}
	})
}

// noticeStop is where stoppingNotices stops the walk of the listener it stops.
type noticeStop int

const (
	// stopBeforeNotice stops the walk after its claim write and before the notice: the notice is
	// not stored.
	stopBeforeNotice noticeStop = iota
	// stopAfterNotice stops the walk after the notice and before the cursor moves: the notice is
	// stored and the confirm is not written.
	stopAfterNotice
)

// stoppingNotices installs, on both of rig's listeners, the expiry notice's publish as a
// publishSeam (cfg.publishExpiryNotice) whose first call, made by the walk of listener stopping,
// stops that walk where stop says and does not return until the test ends, as a listener stopped
// there would never write again: its walk holds the role's guard on that listener, so that
// listener's passes pass the lane over, and it makes no later write. Before it blocks, the call
// lets the other listener walk the lane (released). Every later call publishes as main.go does.
// A test installs it before the passes it makes, which copy the configuration they walk with.
//
// The pass whose walk it stops does not end while the test runs: a test that makes that pass runs
// it on a goroutine of its own and waits for it in a cleanup it registered before this one, so that
// cleanup runs after this one has let the walk go (cleanups run last-in first-out).
func stoppingNotices(t *testing.T, rig *hourRig, role string, stop noticeStop, stopping int, released func()) *publishSeam {
	t.Helper()
	stopped := make(chan struct{})
	rig.t.Cleanup(func() { close(stopped) })
	seam := &publishSeam{role: role, first: func(listener int, publish func() error) error {
		if listener != stopping {
			return publish()
		}
		if stop == stopAfterNotice {
			if err := publish(); err != nil {
				return err
			}
		}
		released()
		<-stopped
		return bus.ErrStreamFull
	}}
	seam.installExpiryNotices(t, rig)
	return seam
}

// R18's two stop rows: a listener whose walk stops between two of its writes for an outbox copy
// whose hour ended leaves a claim, the other listener's walk takes that claim over once it is past
// bus.KeptRoleClaimWindow, and the stream then holds one notice for the copy, under the copy's own
// message id (bus.KeptExpiryMsgID), which only the walk whose confirm landed reports. The rows
// move the listeners' clock past the copy's hour, so every claim reads older than the window the
// moment it is written.
//
//   - c: the walk stops after its claim write and before the notice. The other listener's walk
//     finds no notice stored and stores it.
//   - d: the walk stops after the notice and before the cursor moves. The other listener's walk
//     stores the notice again under the same id, and the stream keeps the one it holds.
//
// Each row fails when its stop is planted one step later: c sees the notice already stored when
// the other listener takes over, and d, whose walk then finishes, sees one call where it wants
// two. Each fails too when its recovery is removed: with a walk that takes an expired claim of an
// outbox copy over ending the copy with no notice (judgeKeptRoleCopy), no walk writes the notice
// line - the stopped walk never confirms, and the walk that takes over sends no notice - so each
// row fails waiting for that line (waitReported).
//
// Dispatch's outbox reading that one notice and reopening the event's delivery once is the outbox's
// own row, which stores one notice twice through bus.Client.PublishKeptCopyExpiry under the copy's
// one message id, as these two walks do (internal/dispatch/outbox,
// TestANoticeStoredAgainByTheWalkThatTookTheClaimOverReopensTheRowOnce).
func TestAnExpiryNoticeReachesDispatchWhenAListenerStopsBetweenItsWrites(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		stop       noticeStop
		heldBefore int
	}{
		{"c a listener stopped after its claim write and before the notice", stopBeforeNotice, 0},
		{"d a listener stopped after the notice and before the cursor moves", stopAfterNotice, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newHourRig(t)
			role := "hour-outbox-stopped-" + strconv.Itoa(int(row.stop))
			held := rig.keep(role, outboxCopy(role, "ses_outbox_stopped_sender", "a Dispatch event whose notice a listener stops in"))
			rig.holdClock(held.stored)
			// The second listener walks first and stops; the first takes its claim over. The first
			// listener's guard is held until the stop, so its passes pass the lane over until then.
			release, taken := rig.listeners[0].cfg.roleKeepDrains.hold(context.Background(), role)
			if !taken {
				t.Fatalf("take role %s's handover guard on the first listener", role)
			}
			// The second listener's pass is the one pass the row does not wait for: its walk stops
			// for good. Its end is this cleanup's, registered before stoppingNotices' own, so it
			// runs after that one has let the walk go, and it ends the pass's context, so the
			// handover does not wait out the retry pause the walk's failed publish earns.
			passCtx, endPass := context.WithCancel(rig.ctx)
			var stoppedPass chan struct{}
			t.Cleanup(func() {
				endPass()
				if stoppedPass != nil {
					testwait.Receive(t, "the stopped listener's pass to end once its walk was let go", stoppedPass)
				}
			})
			var once sync.Once
			stopped := make(chan struct{})
			seam := stoppingNotices(t, rig, role, row.stop, 1, func() {
				once.Do(func() {
					release()
					close(stopped)
				})
			})
			// One pass of the first listener's loop while its guard is held and the copy is inside
			// its hour: it passes the lane over, and the pass that takes the claim over below is a
			// later pass of the same loop (hourListener.sweep), which must still walk the lane from
			// where this one left the walk's start (keptRoleSweep.from).
			sweepPassEnded(rig.ctx, rig.listeners[0].cfg, rig.listeners[0].sweep)
			before := rig.now()
			rig.holdClock(before.Add(time.Hour + time.Minute))
			stoppedPass = make(chan struct{})
			stopping := rig.listeners[1].cfg
			go func() {
				defer close(stoppedPass)
				sweepOnceOff(passCtx, stopping)
			}()
			testwait.Receive(t, "the second listener's walk to stop in the notice's publish", stopped)
			// The first listener's pass takes the stopped walk's claim over; the second listener's
			// passes the lane over, whose guard the stopped walk holds.
			rig.sweep()
			rig.waitPassed(role, held.sequence)
			rig.waitReported(role, expiryNoticeLine, 1)
			rig.sweep()

			calls := seam.assertTakenOver(t, "expiry notice", held, row.heldBefore)
			if calls[0].listener != 1 || calls[1].listener == 1 {
				t.Fatalf("the calls came from listeners %d and %d, want the stopped listener 1 and then the other", calls[0].listener, calls[1].listener)
			}
			for i, call := range calls {
				if call.cursor.DeadLetter != string(deadLetterExpired) {
					t.Fatalf("call %d of the notice's publish found the claim %+v, want an expired claim", i+1, call.cursor)
				}
			}
			notices := rig.expiryNotices(role)
			if len(notices) != 1 {
				t.Fatalf("the stream holds %d expiry notices for the copy, want one: %+v", len(notices), notices)
			}
			assertNoticeOf(t, notices[0], role, held, 1, before.Add(time.Hour), rig.now())
			if stored := rig.count(expiryNoticesStored); stored != 1 {
				t.Fatalf("envoy_role_kept_expiry_notices_total counts %d stored, want one: the walk whose confirm landed", stored)
			}
			if lines := rig.lines(expiryNoticeLine, map[string]any{"role": role}); len(lines) != 1 {
				t.Fatalf("the notice is logged %d times, want once: %v", len(lines), lines)
			}
		})
	}
}
