package supervise

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestOnlyADeliveryThatACompletionEndsOwesAReport(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		request RequestDeliver
		owes    bool
		kind    TaskKind
	}{
		"a phase's task":           {RequestDeliver{ID: "outbox:1", Phase: phase.Implementing}, true, TaskOfPhase},
		"a retrospective":          {RequestDeliver{ID: "outbox:1", RetroRun: 1}, true, TaskOfPhase},
		"a look at production":     {RequestDeliver{ID: "outbox:1", CheckLook: CheckLook{Look: 1}}, true, TaskOfPhase},
		"an operator's task":       {RequestDeliver{ID: "outbox:1"}, false, TaskOfOperator},
		"news of a phase":          {RequestDeliver{ID: "outbox:1", Phase: phase.Implementing, NewsOnly: true}, false, TaskOfNews},
		"the end of a wait":        {RequestDeliver{ID: "outbox:1", Phase: phase.Implementing, WaitID: "wait-1"}, false, TaskOfNews},
		"the controller's message": {RequestDeliver{ID: "outbox:1", Task: ControllerStartMessage}, false, TaskOfControllerStart},
	} {
		r := tc.request
		d := Delivery{ID: r.ID, Task: r.Task, Phase: r.Phase, RetroRun: r.RetroRun, CheckLook: r.CheckLook, NewsOnly: r.NewsOnly, WaitID: r.WaitID}
		if r.reportsBack() != tc.owes || d.reportsBack() != tc.owes || d.Kind() != tc.kind {
			t.Errorf("%s owes a report: %t as a request and %t as a delivery of kind %s, want %t and %s",
				name, r.reportsBack(), d.reportsBack(), d.Kind(), tc.owes, tc.kind)
		}
	}
}

func TestAReportIsOfTheTaskTheClaimOwesItsReportOn(t *testing.T) {
	t.Parallel()
	h, _ := phaseTaskTaken(t)
	want := func(when string, answers map[string]bool) {
		t.Helper()
		for id, is := range answers {
			if got := h.claim().OwesReportOn(id); got != is {
				t.Errorf("%s the claim owes a report on %q: %t, want %t", when, id, got, is)
			}
		}
	}
	want("in the turn that took it", map[string]bool{"row-1": true, "row-0": false, "": false})
	h.must(StreamTurnEnd{Claim: h.token})
	want("after that turn", map[string]bool{"row-1": true, "row-0": false})
	h.must(waitEnded(h))
	want("with a message in the slot", map[string]bool{"row-1": true, "row-2": false})
	h.must(StreamTurnStart{Claim: h.token})
	h.take()
	h.must(StreamTurnEnd{Claim: h.token})
	h.must(RequestDeliver{Claim: h.token, Task: "test the change", ID: "row-3", Phase: phase.Testing, Generation: 1, Entry: 2,
		PhaseAssignment: true, PhaseAssignmentEntry: 2})
	want("after a newer task", map[string]bool{"row-1": false, "row-3": true})
}

// Who ends a session decides whether the task in its slot is kept
// (TestEveryEndOfASessionKeepsOrRetiresThePhaseTaskByWhoEndsIt). The unreported task goes the same way.
func TestAnEndKeepsOrDropsTheUnreportedTaskAsItDoesTheOneInItsSlot(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		end  func(*harness)
		kept bool
	}{
		"the operator's stop of a worker": {func(h *harness) { h.must(RequestStop{Claim: h.token, By: AskedByOperator}) }, true},
		"the daemon's end":                {func(h *harness) { h.must(RequestEnd{Claim: h.token, Reason: "the issue moved to backlog"}) }, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, _ := phaseTaskTaken(t)
			h.must(StreamTurnEnd{Claim: h.token})
			wantCurrent(t, h, "before the end")
			tc.end(h)
			h.wantState(StateQueued)
			for _, when := range []string{"after the end", "after a restart of the daemon"} {
				if got := h.currentTask().Delivery.ID == "row-1"; got != tc.kept {
					t.Errorf("%s row-1 is the current task: %t, want %t", when, got, tc.kept)
				}
				h.restart()
			}
		})
	}
}
