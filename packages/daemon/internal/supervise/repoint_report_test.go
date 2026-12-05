package supervise

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// A process found alive at a stale address (repoint) after its take's turn ended and before the
// report of that turn reached the daemon: the turn ran whole, and the process that ran it is
// alive, so its report, which travels over HTTP apart from the worker stream and is sent again
// until the daemon answers, lands after the stale observation. The task must run once: the report
// of the turn that ran it finishes it, and the relaunched process is not handed it again.
// Repoint holds the live process for the owed report, bounded by the turn-start timeout, just
// as a stale-plugin relaunch does. A repoint during a running turn still cuts it off.
//
// With an immediate repoint, the take goes back as a cut turn before the report arrives.
// The earlier generation's report then finishes nothing and the relaunched process takes
// the task a second time.
func TestARelaunchForAStaleAddressAfterAnEndFrameAndBeforeItsReportRunsItsTaskOnce(t *testing.T) {
	h := waitsHarness(t)
	h.manualTakes()
	h.reach(StateReady)
	number := h.takeOf("implement the plan")
	ran := h.generation()
	h.must(StreamTurnStart{Claim: h.token})
	h.mustQuiet(StreamTurnEnd{Claim: h.token})

	h.observe(runtime.StaleAddress)

	if err := h.m.Handle(h.ctx, RequestTurnOutcome{Claim: h.token, Generation: ran, Sequence: 1, Task: number}); err != nil {
		t.Fatalf("the report of task %d's turn, from the process that ran it: %v", number, err)
	}
	h.m.Wait()
	if h.state() == StateLaunching {
		h.relaunched()
	}
	if p := h.claim().Pending; p != nil && p.Number == number && !p.taken() {
		h.take()
	}
	takes := 0
	for _, took := range h.prompts() {
		if took.Number == number {
			takes++
		}
	}
	if takes != 1 {
		t.Errorf("task %d was taken %d times (%+v), want once: its turn ran whole and its report came", number, takes, h.prompts())
	}
	if finished := h.recordsNaming(finishedLine, number); len(finished) != 1 {
		t.Errorf("task %d was finished %d times, want once, by the report of the turn that ran it", number, len(finished))
	}
	h.wantBudgets(Budgets{})
}
