package supervise

import (
	"errors"
	"testing"
)

// A report's finish the store refused is made again by the end-frame bound, armed wherever the
// report arrived, and armed again after every write the store refuses, until one lands
// (decision 8 of dispatch://INFRA-2811): across a store outage of several bounds the
// task is finished once the store answers, once, by the report. The report can come after its
// turn's end frame, ahead of it — while the claim is still working, where the bound is armed at
// the turn's end — during a compaction with no turn under it, begun after that end, where the
// bound is armed at the compaction's end (compactEnded), or, for a plugin that names no number,
// after the bound already fired and its own write was refused.
//
// The negative controls are the bound armed once and not again after a refused write (finishTask
// with no re-arm): the finish is then lost with the first refusal, and the task stands unfinished
// after the store answers; and the compaction's end arming no bound (compactEnded before this
// change): the finish refused under the compaction is owed with no bound to make it again.
func TestTurnOutcomeFinishTheStoreRefusedIsMadeAgainAcrossAnOutage(t *testing.T) {
	outage := func(t *testing.T, h *takeHarness, number uint64) {
		t.Helper()
		for bound := 1; bound <= 3; bound++ {
			h.advance(testRPC)
			if p := h.claim().Pending; p == nil || p.Number != number {
				t.Fatalf("bound %d of the outage left %+v, want task %d still pending", bound, p, number)
			}
		}
		h.store.fail("RetireDelivery", nil)
		h.advance(testRPC)
		if p := h.claim().Pending; p != nil {
			t.Fatalf("pending %+v a bound after the store answered, want task %d finished", p, number)
		}
		h.wantFinishedOnce(finishedByReport)
	}
	t.Run("a report after its turn's end", func(t *testing.T) {
		h := newTakeHarnessOf(t, queuedClaim(), currentPlugin)
		h.reach(StateReady)
		h.takesTurnEndsWithItsReportToCome()
		number := h.pending().Number
		h.store.fail("RetireDelivery", errBoom)
		if err := h.reportTurn(number, nil); err == nil {
			t.Fatal("the report whose finish the store refused answered no failure")
		}
		outage(t, h, number)
	})
	t.Run("a report ahead of its turn's end frame", func(t *testing.T) {
		h := newTakeHarnessOf(t, queuedClaim(), currentPlugin)
		h.reach(StateReady)
		h.taskTheAgentTook()
		number := h.pending().Number
		h.must(StreamTurnStart{Claim: h.token})
		h.store.fail("RetireDelivery", errBoom)
		if err := h.reportTurn(number, nil); err == nil {
			t.Fatal("the report whose finish the store refused answered no failure")
		}
		h.advance(3 * testRPC)
		// The claim is still working, so no bound is armed until the turn's end frame, and the
		// three bounds that pass make nothing again.
		if _, armed := h.m.timers[TimerFinish]; armed {
			t.Fatal("the end-frame bound is armed while the claim is still working, want it armed at the turn's end")
		}
		if p := h.claim().Pending; p == nil || p.Number != number {
			t.Fatalf("three bounds into the turn the claim holds %+v, want task %d still pending", p, number)
		}
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		outage(t, h, number)
	})
	t.Run("a report during a compaction with no turn under it", func(t *testing.T) {
		h, number, _ := reportToComeOfACurrentPlugin(t)
		release, compacted := h.compactHeld()
		h.store.fail("RetireDelivery", errBoom)
		if err := h.reportTurn(number, nil); err == nil {
			t.Fatal("the report whose finish the store refused answered no failure")
		}
		// The claim is working for the compaction, so no bound is armed at the refusal: the
		// compaction's end arms it, as a turn's end does.
		if h.armed(TimerFinish) {
			t.Fatal("the end-frame bound is armed while the compaction runs, want it armed at the compaction's end")
		}
		release()
		if err := <-compacted; err != nil {
			t.Fatalf("the compaction answered %v, want the claim given back", err)
		}
		h.m.Wait()
		outage(t, h, number)
	})
	t.Run("a report after the bound fired", func(t *testing.T) {
		h := newTakeHarness(t)
		h.reach(StateReady)
		h.takesTurnEndsWithItsReportToCome()
		number := h.pending().Number
		h.store.fail("RetireDelivery", errBoom)
		h.advance(testRPC)
		if err := h.reportTurn(number, nil); err == nil {
			t.Fatal("the report whose finish the store refused answered no failure")
		}
		outage(t, h, number)
	})
}

// A suspension held over a compaction under which the store refused a report's finish, whose stop
// the runtime refuses at the compaction's end, leaves the end-frame bound armed over that finish,
// as the end of a turn leaves it after a refused stop (runHeldAtEnd): the claim is given back idle
// with the finish owed, and the bound makes the finish once the store answers, by the report, ahead
// of the held stop's retry at the probe interval; the held stop then runs (settleThenAfterTurn).
//
// The negative control is a compactEnded that arms no bound after a refused stop: the finish
// refused under the compaction stays owed with no bound to make it again, and the task stands
// pending a bound after the compaction's end.
func TestARefusedHeldStopAtACompactionsEndLeavesTheOwedFinishBounded(t *testing.T) {
	h, number, _ := reportToComeOfACurrentPlugin(t)
	release, compacted := h.compactHeld()
	h.store.fail("RetireDelivery", errBoom)
	if err := h.reportTurn(number, nil); err == nil {
		t.Fatal("the report whose finish the store refused answered no failure")
	}
	if err := h.handle(daemonSuspension(h)); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("the daemon's suspension during the compaction answered %v, want it held for the compaction's end", err)
	}
	h.rt.FailSuspend(errBoom)
	release()
	if err := <-compacted; !errors.Is(err, errBoom) {
		t.Fatalf("the compaction whose held stop the runtime refused answered %v, want that refusal", err)
	}
	h.m.Wait()
	h.wantState(StateIdle)
	if !h.armed(TimerFinish) {
		t.Fatal("no end-frame bound is armed after the refused stop, want one over the finish the store refused")
	}
	h.store.fail("RetireDelivery", nil)
	h.rt.FailSuspend(nil)

	h.advance(testRPC)

	if p := h.claim().Pending; p != nil {
		t.Fatalf("pending %+v a bound after the compaction's end, want task %d finished by its report", p, number)
	}
	h.wantFinishedOnce(finishedByReport)
	h.wantState(StateSuspended)
}
