package supervise

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// wantFinishedTask checks that the numbered report finished the task in memory
// and in the store, rather than leaving it to be taken again.
func (h *takeHarness) wantFinishedTask(number uint64) {
	h.t.Helper()
	if p := h.claim().Pending; p != nil {
		h.t.Fatalf("the claim holds %+v after the let-go, want task %d finished by its report rather than taken back", p, number)
	}
	if stored := h.store.load(h.token); stored.Pending != nil || stored.TaskFinished != number {
		h.t.Fatalf("the store holds %+v with task %d finished, want task %d finished and nothing pending", stored.Pending, stored.TaskFinished, number)
	}
}

// Once the numbered report finishes the task, the next process end records no cut task turn.
func TestARelaunchRecordsNoTaskTurnForADeathBetweenATakesTurnEndAndItsReport(t *testing.T) {
	for _, report := range []struct {
		name  string
		kinds []string
	}{
		{name: "its report names a subagent", kinds: []string{"subagent"}},
		{name: "its report says nothing runs"},
	} {
		for _, tc := range []struct {
			name  string
			end   func(h *takeHarness)
			cause string
			// died and displaced are the record's type, which died and displaced give it
			// (EndedWork.Died, EndedWork.Displaced).
			died, displaced bool
		}{
			{name: "a death", end: func(h *takeHarness) { h.observe(runtime.Gone) },
				cause: endDied(runtime.Observation{Kind: runtime.Gone}), died: true},
			{name: "a repoint", end: func(h *takeHarness) { h.observe(runtime.StaleAddress) }, cause: endRepointed},
			{name: "a stale-plugin relaunch", end: func(h *takeHarness) {
				// The harness's register() walk records h.deps's contract, so the relaunched
				// process comes up on the contract this daemon now speaks.
				h.deps.PluginContract, h.m.deps.PluginContract = testTakeContract+1, testTakeContract+1
				h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})
			}, cause: endStalePlugin},
			{name: "a displacement", end: func(h *takeHarness) { h.observeDisplaced(runtime.Gone) }, cause: endDisplaced, displaced: true},
		} {
			t.Run(tc.name+": "+report.name, func(t *testing.T) {
				h, number := overATakesEndedTurn(t, queuedClaim())
				h.reportActivity(report.kinds...)
				h.mustReport(nil)
				cutOff, at := h.generation(), h.clock.Now()

				tc.end(h)

				h.wantState(StateLaunching)
				h.wantFinishedTask(number)
				sent := len(h.prompts())
				if len(report.kinds) == 0 {
					if tc.displaced {
						// The judgement stands for a later report of the same launch, told
						// already since it ended nothing to tell (markDisplaced).
						h.wantEnded(EndedWork{At: at, Cause: tc.cause, Displaced: true, Generation: cutOff, Told: true})
					} else {
						h.wantNoEnded()
					}
					h.relaunched()
					h.m.Wait()
					h.wantPrompts(sent)
					return
				}
				h.wantEnded(EndedWork{At: at, Cause: tc.cause, Died: tc.died, Displaced: tc.displaced, Generation: cutOff,
					Background: true, Kinds: report.kinds, Reported: true})
				h.wantEndedLine(tc.cause)
				h.relaunched()
				told := h.mustTake()
				wantSays(t, told, "Your previous process ended because "+tc.cause+".", saysSubagentStopped)
				wantSaysNot(t, told, saysTaskTurn, saysTurnCut, "the daemon recorded no cause")
			})
		}
	}
}

// A report whose finish the store refused still decides the task during a compaction.
func TestALetGoDuringACompactionAfterATakesTurnEndedFinishesItsTask(t *testing.T) {
	for _, tc := range []struct {
		name  string
		end   func(h *takeHarness)
		cause string
		died  bool
	}{
		{name: "a death", end: func(h *takeHarness) { h.observe(runtime.Gone) },
			cause: endDied(runtime.Observation{Kind: runtime.Gone}), died: true},
		{name: "a stale-plugin relaunch", end: func(h *takeHarness) {
			// The harness's register() walk records h.deps's contract, so the relaunched
			// process comes up on the contract this daemon now speaks.
			h.deps.PluginContract, h.m.deps.PluginContract = testTakeContract+1, testTakeContract+1
			h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})
		}, cause: endStalePlugin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTakeHarnessOf(t, controllerClaim())
			h.reach(StateIdle)
			h.takesTurnEndsWithItsReportToCome()
			number := h.pending().Number
			h.advance(time.Second)
			h.reportActivity("subagent")
			release, compacted := h.compactHeld()
			letGo, at := h.generation(), h.clock.Now()
			h.store.fail("RetireDelivery", errBoom)
			if err := h.reportTurn(number, nil); err == nil {
				t.Fatal("the report unexpectedly finished the task while the store refused its write")
			}
			h.store.fail("RetireDelivery", nil)

			tc.end(h)

			h.wantState(StateLaunching)
			h.wantEnded(EndedWork{At: at, Cause: tc.cause, Died: tc.died, Generation: letGo,
				Background: true, Kinds: []string{"subagent"}, Reported: true})
			h.wantFinishedTask(number)
			release()
			if err := <-compacted; !errors.Is(err, ErrCompactProcessGone) {
				t.Fatalf("the compaction whose process was let go answered %v, want ErrCompactProcessGone", err)
			}
			h.m.Wait()
			sent := len(h.prompts())
			h.relaunched()
			h.m.Wait()
			h.wantPrompts(sent)
		})
	}
}
