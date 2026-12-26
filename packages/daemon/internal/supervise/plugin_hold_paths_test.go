package supervise

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// Every automatic replacement path reads the hold, one row for each cell of the plan's entry
// point and case cross table that names this test: the boot pass and the sweep (refreshPlugin,
// posted with a credit, which a hold gives back), the turn-end retry (afterTurn), a stale
// re-registration (reregister, staleRegistration), the activity trigger (RequestActivity, and the
// uncredited StalePlugin internal/daemon's raiseStaleRefresh posts after it, in a turn or not) and
// the turn of a parked wake (runWake). Each row reads the outcome of the decision table: a hold
// replaces nothing and names itself once (wantHeld), a turn's hold keeps its own line
// (wantTurnHeld), and a replacement the rule lets through parks the wake the lane always parked
// (wantRelaunchedAtItsWake). A held re-registration is accepted: no refusal, which an old plugin
// exits on, no relaunch and no charge. Beside the cells: a current claim, repeated passes and
// registrations, the project controller, the contracts around the daemon's own, the operator's
// stop and suspension of a held claim, a re-registration over a parked wake, the one line a hold
// writes for each change of what holds it, and the line a hold writes again once it comes back
// after the rule let the replacement through.
func TestEveryAutomaticReplacementPathReadsTheHold(t *testing.T) {
	t.Parallel()
	type row struct {
		name string
		run  func(t *testing.T)
	}
	var rows []row
	for _, trigger := range []string{"boot", "sweep"} {
		rows = append(rows,
			row{trigger + "/turn", func(t *testing.T) {
				r := newHoldRig(t, StateWorking)
				r.mark()
				r.pass(trigger)
				r.wantTurnHeld(trigger)
			}},
			row{trigger + "/background", func(t *testing.T) {
				r := newHoldRig(t, StateIdle)
				r.queueTask()
				r.reportActivity("async-job")
				r.mark()
				r.pass(trigger)
				r.wantHeld(HoldBackground, trigger, ActivityReport{At: r.clock.Now(), Kinds: []string{"async-job"}}, nil)
			}},
			row{trigger + "/settled", func(t *testing.T) {
				r := newHoldRig(t, StateIdle)
				r.reportActivity()
				r.mark()
				r.pass(trigger)
				r.wantRelaunchedAtItsWake(WakePluginRefresh)
			}},
			row{trigger + "/unreported", func(t *testing.T) {
				r := newHoldRig(t, StateIdle)
				r.queueTask()
				r.mark()
				r.pass(trigger)
				r.wantHeld(HoldUnreported, trigger, ActivityReport{}, nil)
			}},
			row{trigger + "/read-failed", func(t *testing.T) {
				r := newHoldRig(t, StateIdle)
				r.queueTask()
				r.reportActivity()
				r.store.fail("ClaimActivity", errActivityRead)
				r.mark()
				r.pass(trigger)
				r.wantHeld(HoldReadFailed, trigger, ActivityReport{}, errActivityRead)
			}},
		)
	}
	for _, testCase := range []struct {
		name  string
		kinds []string
		hold  RefreshHold
	}{
		{name: "unreported", hold: HoldUnreported},
		{name: "background", kinds: []string{"async-job"}, hold: HoldBackground},
		{name: "settled"},
	} {
		rows = append(rows, row{"restored-hello/" + testCase.name, func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.advance(time.Second)
			r.must(StreamTurnStart{Claim: r.token})
			r.queueTask()
			var reported ActivityReport
			if testCase.hold != HoldUnreported {
				r.reportActivity(testCase.kinds...)
				reported = ActivityReport{At: r.clock.Now(), Kinds: testCase.kinds}
			}
			r.deps = r.m.deps
			r.restart()
			if !r.m.askFirst {
				t.Fatal("the restored claim has no turn to ask its reconnected shim about")
			}
			queueAhead(r.harness, 1)
			r.mark()
			r.pass("boot")
			r.wantTurnHeld("boot")
			r.mark()
			generation := r.generation()
			r.conn.SetStreaming(false)

			r.must(StreamHello{Claim: r.token, Generation: generation})
			r.wantState(StateIdle)

			if testCase.hold != HoldNone {
				r.wantHeld(testCase.hold, "boot", reported, nil)
				if got := r.generation(); got != generation {
					t.Errorf("the held hello advanced generation to %d, want %d", got, generation)
				}
				r.wantCalls("Resume", 0)
				r.gate.wantAsks(t, "the restored hello whose turn ended over held work", refreshAsks{asked: 1, granted: 1, released: 1})
				return
			}
			r.wantStarts(r.token, r.started)
			r.wantRelaunchedAtItsWake(WakePluginRefresh)
			r.wantCalls("Resume", 1)
			if c := r.claim(); c.Generation != generation+1 || c.PluginRelaunchFor != refreshContract {
				t.Errorf("the settled hello left generation %d marked for contract %d, want %d marked for %d",
					c.Generation, c.PluginRelaunchFor, generation+1, refreshContract)
			}
			r.wantBudgets(r.budgets)
			if lines := r.logs.lines("relaunching it onto the current plugin", "trigger=boot"); len(lines) != 1 {
				t.Errorf("the restored hello logged %v, want one relaunch through the original boot entry", lines)
			}
			r.gate.wantAsks(t, "the restored hello whose settled turn released its refresh", refreshAsks{asked: 2, granted: 2, released: 2})
		}})
	}
	rows = append(rows,
		row{"sweep/repeated", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.reportActivity("subagent")
			r.mark()
			for range 3 {
				r.pass("sweep")
			}
			r.wantHeld(HoldBackground, "sweep", ActivityReport{At: r.clock.Now(), Kinds: []string{"subagent"}}, nil)
			r.gate.wantAsks(t, "three passes over a held claim", refreshAsks{asked: 3, granted: 3, released: 3})
		}},

		row{"turn-end/turn", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.reportActivity()
			release, compacted := r.compactHeld()
			r.must(StreamTurnStart{Claim: r.token})
			r.mark()
			r.pass("sweep")
			r.mustQuiet(StreamTurnEnd{Claim: r.token})
			r.wantState(StateWorking)
			r.wantTurnHeld("sweep")
			release()
			if err := <-compacted; err != nil {
				t.Fatalf("the compaction answered %v, want nil", err)
			}
			r.m.Wait()
			r.wantRelaunchedAtItsWake(WakePluginRefresh)
		}},
		row{"turn-end/background", func(t *testing.T) {
			r := newHoldRig(t, StateWorking)
			r.pass("sweep")
			r.reportActivity("async-job")
			r.mark()
			r.must(StreamTurnEnd{Claim: r.token})
			r.wantHeld(HoldBackground, "sweep", ActivityReport{At: r.clock.Now(), Kinds: []string{"async-job"}}, nil)
		}},
		row{"turn-end/settled", func(t *testing.T) {
			r := newHoldRig(t, StateWorking)
			r.pass("sweep")
			r.reportActivity()
			r.mark()
			r.must(StreamTurnEnd{Claim: r.token})
			r.wantRelaunchedAtItsWake(WakePluginRefresh)
		}},
		row{"turn-end/unreported", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.reportActivity()
			reported := r.clock.Now()
			r.advance(time.Second)
			r.must(RequestDeliver{Claim: r.token, Task: "implement the plan", ID: "outbox:42", Row: 42, Generation: 7})
			r.must(StreamTurnStart{Claim: r.token})
			r.wantState(StateWorking)
			r.pass("sweep")
			r.mark()
			r.mustQuiet(StreamTurnEnd{Claim: r.token})
			r.wantHeld(HoldUnreported, "sweep", ActivityReport{At: reported}, nil)
		}},
		row{"turn-end/read-failed", func(t *testing.T) {
			r := newHoldRig(t, StateWorking)
			r.pass("sweep")
			r.reportActivity()
			r.store.fail("ClaimActivity", errActivityRead)
			r.mark()
			r.must(StreamTurnEnd{Claim: r.token})
			r.wantHeld(HoldReadFailed, "sweep", ActivityReport{}, errActivityRead)
		}},

		row{"reregister/turn", func(t *testing.T) {
			r := newHoldRig(t, StateWorking)
			r.mark()
			if err := r.reregister(); err != nil {
				t.Fatalf("the stale re-registration in a turn = %v, want it accepted", err)
			}
			r.wantTurnHeld("registration")
		}},
		row{"reregister/background", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.queueTask()
			r.reportActivity("async-job")
			r.mark()
			if err := r.reregister(); err != nil {
				t.Fatalf("the stale re-registration over background work = %v, want it accepted", err)
			}
			r.wantHeld(HoldBackground, "registration", ActivityReport{At: r.clock.Now(), Kinds: []string{"async-job"}}, nil)
		}},
		row{"reregister/settled", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.reportActivity()
			r.mark()
			var refusal claim.Refusal
			if err := r.reregister(); !errors.As(err, &refusal) || refusal != claim.StalePluginContract(staleContract, refreshContract) {
				t.Fatalf("the stale re-registration of a settled process = %v, want the refusal naming %d and %d", err, staleContract, refreshContract)
			}
			r.wantRelaunchedAtItsWake(WakeLaunch)
			r.wantBudgets(r.budgets)
		}},
		row{"reregister/unreported", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.queueTask()
			r.mark()
			if err := r.reregister(); err != nil {
				t.Fatalf("the stale re-registration of a process that has not reported = %v, want it accepted", err)
			}
			r.wantHeld(HoldUnreported, "registration", ActivityReport{}, nil)
		}},
		row{"reregister/read-failed", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.queueTask()
			r.reportActivity()
			r.store.fail("ClaimActivity", errActivityRead)
			r.mark()
			if err := r.reregister(); err != nil {
				t.Fatalf("the stale re-registration whose report the store cannot read = %v, want it accepted", err)
			}
			r.wantHeld(HoldReadFailed, "registration", ActivityReport{}, errActivityRead)
		}},
		row{"reregister/repeated", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.reportActivity("subagent")
			r.mark()
			for i := range 3 {
				if err := r.reregister(); err != nil {
					t.Fatalf("stale re-registration %d over background work = %v, want it accepted", i+1, err)
				}
			}
			r.wantHeld(HoldBackground, "registration", ActivityReport{At: r.clock.Now(), Kinds: []string{"subagent"}}, nil)
		}},

		row{"activity/turn", func(t *testing.T) {
			r := newHoldRig(t, StateWorking)
			r.mark()
			if err := r.reportsThroughTheMachine(); err != nil {
				t.Errorf("the settled report of a stale claim in a turn = %v, want it recorded", err)
			}
			r.wantStoredReport(ActivityReport{At: r.clock.Now()})
			if lines := r.records.of(turnHoldLine); len(lines) != r.turnLines {
				t.Errorf("the report alone logged %d lines that the relaunch waits for the turn, want none: recording a report raises nothing", len(lines)-r.turnLines)
			}
			r.must(StalePlugin{Claim: r.token, Trigger: "activity"})
			r.wantTurnHeld("activity")
			r.must(StreamTurnEnd{Claim: r.token})
			r.wantRelaunchedAtItsWake(WakePluginRefresh)
			if lines := r.logs.lines("relaunching it onto the current plugin", "trigger=activity"); len(lines) != 1 {
				t.Errorf("logged %v, want one relaunch raised by the activity trigger", lines)
			}
		}},
		row{"activity/settled", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.mark()
			if err := r.reportsThroughTheMachine(); err != nil {
				t.Errorf("the settled report of a stale claim = %v, want it recorded", err)
			}
			r.wantStoredReport(ActivityReport{At: r.clock.Now()})
			r.must(StalePlugin{Claim: r.token, Trigger: "activity"})
			r.gate.wantAsks(t, "the activity trigger's post, which carries no credit", refreshAsks{asked: 1, granted: 1})
			r.wantRelaunchedAtItsWake(WakePluginRefresh)
		}},
		row{"activity/read-failed", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.queueTask()
			if err := r.reportsThroughTheMachine(); err != nil {
				t.Errorf("the settled report of a stale claim = %v, want it recorded", err)
			}
			r.wantStoredReport(ActivityReport{At: r.clock.Now()})
			r.store.fail("ClaimActivity", errActivityRead)
			r.mark()
			r.must(StalePlugin{Claim: r.token, Trigger: "activity"})
			r.wantHeld(HoldReadFailed, "activity", ActivityReport{}, errActivityRead)
			r.gate.wantAsks(t, "the held activity post", refreshAsks{})
		}},
		row{"activity/repeated", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.mark()
			for i := range 3 {
				if err := r.reportsThroughTheMachine(); err != nil {
					t.Errorf("settled report %d of a stale claim = %v, want it recorded", i+1, err)
				}
				r.must(StalePlugin{Claim: r.token, Trigger: "activity"})
			}
			r.wantStoredReport(ActivityReport{At: r.clock.Now()})
			r.gate.wantAsks(t, "three activity posts over one refresh", refreshAsks{asked: 1, granted: 1})
			r.wantRelaunchedAtItsWake(WakePluginRefresh)
			r.wantWakeLine(r.token, "kind=plugin-refresh")
		}},
		row{"activity/turn-moved", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.queueTask()
			if err := r.reportsThroughTheMachine(); err != nil {
				t.Errorf("the settled report of a stale claim = %v, want it recorded", err)
			}
			reported := r.clock.Now()
			r.wantStoredReport(ActivityReport{At: reported})
			r.ownTurn()
			r.mark()
			r.must(StalePlugin{Claim: r.token, Trigger: "activity"})
			r.wantHeld(HoldUnreported, "activity", ActivityReport{At: reported}, nil)
		}},

		row{"wake/turn", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.reportActivity()
			r.mark()
			r.pass("sweep")
			waiting := r.wantWaitingWake(WakePluginRefresh)
			r.must(RequestDeliver{Claim: r.token, Task: "review the pull request", ID: "outbox:42", Row: 42, Generation: 7})
			r.must(StreamTurnStart{Claim: r.token})
			r.advance(waiting.At.Sub(r.clock.Now()))
			r.wantState(StateWorking)
			r.wantStarts(r.token, r.started)
			if lines := r.records.of(overturnedLine); len(lines) != 1 {
				t.Errorf("logged %d lines that the refresh's fact is gone, want one", len(lines))
			}
			if lines := r.records.of(holdLine); len(lines) != 0 {
				t.Errorf("logged %d hold lines, want none: the turn keeps its own line", len(lines))
			}
			r.gate.wantAsks(t, "the wake whose turn found a turn", refreshAsks{asked: 1, granted: 1, released: 1})
		}},
		row{"wake/background", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.reportActivity()
			r.pass("sweep")
			waiting := r.wantWaitingWake(WakePluginRefresh)
			r.queueTask()
			r.reportActivity("subagent")
			reported := r.clock.Now()
			r.mark()
			r.advance(waiting.At.Sub(r.clock.Now()))
			r.wantHeld(HoldBackground, "wake", ActivityReport{At: reported, Kinds: []string{"subagent"}}, nil)
		}},
		row{"wake/settled", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.reportActivity()
			r.mark()
			r.pass("sweep")
			r.wantRelaunchedAtItsWake(WakePluginRefresh)
			r.gate.wantAsks(t, "the refresh that ran its turn", refreshAsks{asked: 1, granted: 1, released: 1})
		}},
		row{"wake/unreported", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.reportActivity()
			reported := r.clock.Now()
			r.pass("sweep")
			waiting := r.wantWaitingWake(WakePluginRefresh)
			r.ownTurn()
			r.mark()
			r.advance(waiting.At.Sub(r.clock.Now()))
			r.wantHeld(HoldUnreported, "wake", ActivityReport{At: reported}, nil)
		}},
		row{"wake/read-failed", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.reportActivity()
			r.pass("sweep")
			waiting := r.wantWaitingWake(WakePluginRefresh)
			r.queueTask()
			r.store.fail("ClaimActivity", errActivityRead)
			r.mark()
			r.advance(waiting.At.Sub(r.clock.Now()))
			r.wantHeld(HoldReadFailed, "wake", ActivityReport{}, errActivityRead)
		}},

		row{"current", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.m.deps.PluginContract = r.claim().PluginContract
			r.mark()
			r.pass("sweep")
			if err := r.handle(RequestRegister{Claim: r.token, Generation: r.generation(), Session: session,
				SessionFile: sessionFile, CapabilityHash: []byte("capability"), PluginContract: r.m.deps.PluginContract}); err != nil {
				t.Fatalf("the current re-registration = %v, want it accepted", err)
			}
			r.wantStarts(r.token, r.started)
			if held := r.m.View().WakeWaiting; held != nil {
				t.Errorf("the current claim holds the wake %+v, want none", held)
			}
			for _, message := range []string{holdLine, turnHoldLine} {
				if lines := r.records.of(message); len(lines) != 0 {
					t.Errorf("logged %d lines %q, want none: a current claim is no stale one", len(lines), message)
				}
			}
			r.gate.wantAsks(t, "a pass over a current claim", refreshAsks{asked: 1, granted: 1, released: 1})
		}},

		row{"repeated", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.queueTask()
			r.reportActivity("async-job")
			r.mark()
			for i := range 3 {
				r.pass("sweep")
				if err := r.reregister(); err != nil {
					t.Fatalf("stale re-registration %d over background work = %v, want it accepted", i+1, err)
				}
			}
			r.wantHeld(HoldBackground, "sweep", ActivityReport{At: r.clock.Now(), Kinds: []string{"async-job"}}, nil)
			r.gate.wantAsks(t, "three passes over a held claim", refreshAsks{asked: 3, granted: 3, released: 3})
		}},

		row{"controller-idle", func(t *testing.T) { wantControllerRelaunchedAtOnce(t, StateReady) }},
		row{"controller-turn", func(t *testing.T) { wantControllerRelaunchedAtOnce(t, StateWorking) }},

		row{"contract-below", func(t *testing.T) { wantContractHeld(t, 1) }},
		row{"contract-above", func(t *testing.T) { wantContractHeld(t, -1) }},
		row{"contract-equal", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.m.deps.PluginContract = r.claim().PluginContract
			r.mark()
			r.pass("sweep")
			r.wantStarts(r.token, r.started)
			if lines := r.records.of(holdLine); len(lines) != 0 {
				t.Errorf("logged %d hold lines over a claim at the daemon's contract, want none", len(lines))
			}
		}},

		row{"operator-stop", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.reportActivity("async-job")
			r.mark()
			r.pass("sweep")
			r.wantHeld(HoldBackground, "sweep", ActivityReport{At: r.clock.Now(), Kinds: []string{"async-job"}}, nil)
			r.must(RequestStop{Claim: r.token, By: SuspendedByOperator})
			if c := r.claim(); c.State != StateRetired || c.Locator != nil {
				t.Errorf("the claim is %s recording %+v, want it retired with the held process let go", c.State, c.Locator)
			}
			r.wantStarts(r.token, r.started)
		}},
		row{"operator-suspend", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.reportActivity("async-job")
			r.mark()
			r.pass("sweep")
			r.wantHeld(HoldBackground, "sweep", ActivityReport{At: r.clock.Now(), Kinds: []string{"async-job"}}, nil)
			r.must(RequestSuspend{Claim: r.token, Reason: "the operator drains the tree", By: SuspendedByOperator})
			if c := r.claim(); c.State != StateSuspended || c.SuspendedBy != SuspendedByOperator || c.Locator != nil {
				t.Errorf("the claim is %s suspended by %q recording %+v, want it suspended by the operator with the held process let go",
					c.State, c.SuspendedBy, c.Locator)
			}
			if stops := r.calls("Suspend"); len(stops) != 1 || stops[0].Locator != r.kept {
				t.Errorf("stopped %+v, want the held process %+v once", stops, r.kept)
			}
			r.wantStarts(r.token, r.started)
		}},

		row{"reregister-over-wake", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.reportActivity()
			r.mark()
			r.pass("sweep")
			waiting := r.wantWaitingWake(WakePluginRefresh)
			var refusal claim.Refusal
			if err := r.reregister(); !errors.As(err, &refusal) || refusal != claim.StalePluginContract(staleContract, refreshContract) {
				t.Fatalf("the re-registration over the parked wake = %v, want the refusal naming %d and %d", err, staleContract, refreshContract)
			}
			r.wantStarts(r.token, r.started)
			r.wantWakeDueAt(waiting)
			r.wantBudgets(r.budgets)
			r.wantRelaunchedAtItsWake(WakePluginRefresh)
			r.wantBudgets(r.budgets)
		}},

		row{"one-line", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.reportActivity("async-job")
			r.mark()
			for range 3 {
				r.pass("sweep")
			}
			r.ownTurn()
			for range 3 {
				r.pass("sweep")
			}
			r.wantNothingReplaced()
			lines := r.records.of(holdLine)
			if len(lines) != 2 {
				t.Fatalf("logged %d hold lines over six passes, want two: one for the background work and one once the turn left it unreported", len(lines))
			}
			r.wantAttr(lines[0], "hold", string(HoldBackground))
			r.wantAttr(lines[1], "hold", string(HoldUnreported))
		}},

		row{"line-again", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.reportActivity("async-job")
			r.mark()
			r.pass("sweep")
			r.reportActivity()
			r.pass("sweep")
			waiting := r.wantWaitingWake(WakePluginRefresh)
			r.reportActivity("async-job")
			r.advance(waiting.At.Sub(r.clock.Now()))
			r.wantNothingReplaced()
			lines := r.records.of(holdLine)
			if len(lines) != 2 {
				t.Fatalf("logged %d hold lines, want two: the sweep's hold and the wake's, after the settled report let the replacement through between them", len(lines))
			}
			r.wantAttr(lines[0], "hold", string(HoldBackground))
			r.wantAttr(lines[0], "trigger", "sweep")
			r.wantAttr(lines[1], "hold", string(HoldBackground))
			r.wantAttr(lines[1], "trigger", "wake")
		}},

		row{"line-after-turn", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.reportActivity("async-job")
			r.mark()
			r.pass("sweep")
			r.advance(time.Second)
			r.must(StreamTurnStart{Claim: r.token})
			r.pass("sweep")
			if lines := r.records.of(turnHoldLine); len(lines) != r.turnLines+1 {
				t.Fatalf("logged %d lines that the relaunch waits for the turn, want one since the turn began", len(lines)-r.turnLines)
			}
			r.advance(time.Second)
			r.reportActivity("async-job")
			reported := r.clock.Now()
			r.mustQuiet(StreamTurnEnd{Claim: r.token})
			r.wantState(StateIdle)
			r.wantNothingReplaced()
			lines := r.records.of(holdLine)
			if len(lines) != 2 {
				t.Fatalf("logged %d hold lines, want two: the sweep's hold and the turn's end, after the turn's hold between them", len(lines))
			}
			r.wantAttr(lines[0], "hold", string(HoldBackground))
			r.wantAttr(lines[1], "hold", string(HoldBackground))
			r.wantAttr(lines[1], "trigger", "sweep")
			r.wantAttr(lines[1], "reportedAt", fmt.Sprint(reported))
		}},
	)
	for _, row := range rows {
		t.Run(row.name, row.run)
	}
}

func wantControllerRelaunchedAtOnce(t *testing.T, state ClaimState) {
	t.Helper()
	h, gate := gatedHarness(t, wakeRate)
	h.deps.PluginContract = refreshContract
	c := stalePluginClaim(controllerClaim(), staleContract)
	c.State = state
	if state == StateWorking {
		c.Pending = &Delivery{ID: "delivery-1", Task: controllerStart, QueuedAt: epoch, DeliveredAt: epoch, ConfirmedAt: epoch}
	}
	controller := h.machineFor(c)
	h.must(RequestSpawn{Claim: h.token})

	h.mustPostTo(controller, StalePlugin{Claim: c.Token, Trigger: "sweep"})

	h.wantStarts(c.Token, 1)
	h.wantWakeLine(c.Token, "kind=plugin-refresh", "waited=false", "paced=false")
	for _, message := range []string{holdLine, turnHoldLine} {
		if lines := h.records.of(message); len(lines) != 0 {
			t.Errorf("logged %d lines %q, want none: the controller is never held", len(lines), message)
		}
	}
	gate.wantAsks(t, "the controller's relaunch", refreshAsks{})
}

func wantContractHeld(t *testing.T, below int) {
	t.Helper()
	r := newHoldRig(t, StateIdle)
	r.m.deps.PluginContract = r.claim().PluginContract + below
	r.queueTask()
	r.mark()
	r.pass("sweep")
	r.wantHeld(HoldUnreported, "sweep", ActivityReport{}, nil)
}
