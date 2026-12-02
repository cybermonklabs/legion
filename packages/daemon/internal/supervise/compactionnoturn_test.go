package supervise

import (
	"errors"
	"strings"
	"testing"
)

// A suspension that may not be held (RequestSuspend.NeverHold) that meets a compaction with no
// turn under it is refused, records nothing, and is told that the claim's session is being
// compacted: no turn runs for it to have waited for (holdSuspension, reportWaitNow). The
// compaction then gives the claim back as it would have.
//
// The negative control is the refusal's reason read off the stored state alone
// (`m.claim.State != StateWorking` before this change): it says the agent is in a turn.
func TestASuspensionThatIsNeverHeldIsToldOfTheCompactionWithNoTurnUnderIt(t *testing.T) {
	h, _, _ := reportToComeOfACurrentPlugin(t)
	release, compacted := h.compactHeld()

	err := h.handle(RequestSuspend{Claim: h.token, Reason: "a fresh session was asked for",
		By: SuspendedByOperator, NeverHold: true})

	var refused *RefusedError
	if !errors.As(err, &refused) || refused.State != StateWorking {
		t.Fatalf("the suspension returned %v, want a refusal naming %s", err, StateWorking)
	}
	if !strings.Contains(refused.Reason, "being compacted") || strings.Contains(refused.Reason, "in a turn") {
		t.Fatalf("the refusal says %q, want it to name the compaction and no turn", refused.Reason)
	}
	if c := h.claim(); c.SuspensionHeld {
		t.Fatalf("the claim reports %+v, want nothing held for the compaction's end", c)
	}
	release()
	if err := <-compacted; err != nil {
		t.Fatalf("the compaction answered %v, want the claim given back", err)
	}
	h.m.Wait()
	h.wantState(StateIdle)
	h.wantCalls("Suspend", 0)
}

// A held suspension whose deadline comes while a compaction with no turn under it runs, after the
// take's turn ended with its report still to come, cuts off no turn: the take is where the wait
// for its report says (reportWaitNow), so the wait's one take-back takes the task back with the
// note of a cut turn, by the hold's deadline (reportMissed), and the stop lands. The resumed
// process takes the task once, behind that note.
//
// The negative control is the deadline read off the stored state (`m.claim.State ==
// StateWorking` before this change): it logs a turn stopped mid-turn, and the take-back names the
// turn the deadline ended rather than the report that did not come.
func TestAHeldDeadlineDuringACompactionAfterTheTakesTurnIsTheReportsBound(t *testing.T) {
	h, number, stops := reportToComeOfACurrentPlugin(t)
	release, compacted := h.compactHeld()
	holdsTakeSuspension(h)

	h.advance(testStop)

	h.wantState(StateSuspended)
	h.wantCalls("Suspend", stops+1)
	h.wantTakenBackWithItsNote(number)
	if lines := h.logs.lines(reportMissedLine, "the held suspension's deadline"); len(lines) != 1 {
		t.Fatalf("logged %q, want the report's take-back by the hold's deadline once", lines)
	}
	if lines := h.logs.lines("suspending it mid-turn"); len(lines) != 0 {
		t.Fatalf("logged %q, want no turn stopped mid-turn", lines)
	}
	release()
	if err := <-compacted; !errors.Is(err, ErrCompactProcessGone) {
		t.Fatalf("the compaction whose process the hold stopped answered %v, want ErrCompactProcessGone", err)
	}
	h.m.Wait()
	h.wantTakenOnceMore(number, resumedTakeByTheOperator)
}

// The stale-plugin relaunch of the controller's claim waits out no turn and no compaction
// (refreshPlugin), but it waits for the report of its take's turn as every claim's does: over a
// compaction with no turn under it, begun after that turn ended with its report still to come,
// the relaunch waits, the compaction's end leaves it waiting for the report (endNothingHeld), and
// the report finishes the task once before the relaunch runs. The relaunched process takes nothing
// of the task.
//
// The negative control is the report's wait read only where the claim is not stored working
// (`m.claim.State != StateWorking && m.reportHolds()` before this change): the relaunch runs
// mid-compaction, takes the task back as a cut turn, and the relaunched process runs again a task
// whose turn ran whole.
func TestTheControllersStaleRelaunchDuringACompactionWaitsForTheReport(t *testing.T) {
	h := newTakeHarnessOf(t, controllerClaim(), currentPlugin)
	h.reach(StateReady)
	h.takesTurnEndsWithItsReportToCome()
	number, stops := h.pending().Number, len(h.calls("Suspend"))
	release, compacted := h.compactHeld()
	h.deps.PluginContract, h.m.deps.PluginContract = testTakeContract+1, testTakeContract+1

	h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})

	h.wantState(StateWorking)
	h.wantCalls("Resume", 0)
	h.wantTakesTurnStanding(number, "under the compaction,")
	release()
	if err := <-compacted; err != nil {
		t.Fatalf("the compaction answered %v, want the claim given back", err)
	}
	h.m.Wait()
	h.wantStillAwaitingItsReport(number, stops)

	h.mustReport(nil)

	h.wantState(StateLaunching)
	h.wantCalls("Resume", 1)
	h.wantFinishedOnce(finishedByReport)
	h.wantTakenNoMore(number, relaunchedTakeToReady)
}

// The line of work that begins to wait for the report of the take's turn (reportWaitsLine) is
// written once for a stale-plugin relaunch: where it begins to wait — at the end of the turn or of
// the compaction it was held for — and not again at a later end that leaves it waiting as it was.
// Two orders, on a plugin that names its task's number: the relaunch held for the take's turn, then
// a compaction begun after that turn's end and ended before its report; and the relaunch held for
// such a compaction, whose end begins its wait. The report then finishes the task once, and the
// relaunch runs at that finish.
//
// The negative control is the commit under this change, whose compaction's end ran what was held
// whatever the take (compactEnded's afterTurn): in the first order the relaunch was decided again
// there and began to wait for the report a second time, writing the line twice.
func TestTakesReportWaitIsLoggedOnceForAStaleRelaunchAcrossACompaction(t *testing.T) {
	stale := func(h *takeHarness) {
		h.deps.PluginContract, h.m.deps.PluginContract, h.m.deps.PluginRelaunchable = testTakeContract+1, testTakeContract+1, true
		h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})
	}
	for _, tc := range []struct {
		name             string
		turn, compaction func(h *takeHarness)
	}{
		{"held for the take's turn", stale, func(*takeHarness) {}},
		{"held for the compaction", func(*takeHarness) {}, stale},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTakeHarnessOf(t, queuedClaim(), currentPlugin)
			h.reach(StateReady)
			h.taskTheAgentTook()
			number := h.pending().Number
			h.must(StreamTurnStart{Claim: h.token})
			tc.turn(h)
			h.mustQuiet(StreamTurnEnd{Claim: h.token})
			release, compacted := h.compactHeld()
			tc.compaction(h)
			release()
			if err := <-compacted; err != nil {
				t.Fatalf("the compaction answered %v, want the claim given back", err)
			}
			h.m.Wait()

			if lines := h.logs.lines(reportWaitsLine, "held=relaunch"); len(lines) != 1 {
				t.Fatalf("logged %q, want the relaunch's wait for the report once", lines)
			}
			h.wantStillAwaitingItsReport(number, 0)
			h.mustReport(nil)
			h.wantState(StateLaunching)
			h.wantCalls("Resume", 1)
			h.wantFinishedOnce(finishedByReport)
			h.wantTakenNoMore(number, relaunchedTakeToReady)
		})
	}
}
