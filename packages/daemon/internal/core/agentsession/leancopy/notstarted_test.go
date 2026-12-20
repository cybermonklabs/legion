package leancopy_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

// stepDropsNotStarted plants a core whose status type lacks not_started, so a not_started result
// never reaches its step: the call stays open, the step's results are never all in, and the turn
// never ends.
func stepDropsNotStarted(s agentsession.State, e agentsession.Event) (agentsession.State, []agentsession.Effect) {
	if r, ok := e.(agentsession.ToolResult); ok && r.Status == agentsession.ResultNotStarted {
		return s, nil
	}
	return agentsession.Step(s, e)
}

// endsAfterNotStarted runs the saved schedule not-started.sched and says whether its not_started
// result closed the call and called the model again, and whether the turn ended.
func endsAfterNotStarted(t *testing.T, step stepFn) (calledAgain, ended bool) {
	t.Helper()
	r, ok := schedules(t)["not-started.sched"]
	if !ok {
		t.Fatal("UNKNOWN: the saved schedule not-started.sched is missing, so the check saw nothing")
	}
	s := r.start
	for _, e := range r.events {
		next, effects := step(s, e)
		for _, effect := range effects {
			switch eff := effect.(type) {
			case agentsession.CallModel:
				if _, ok := e.(agentsession.ToolResult); ok && eff.Step == 2 {
					calledAgain = true
				}
			case agentsession.EndTurn:
				ended = eff.Code == agentsession.CodeDone
			}
		}
		s = next
	}
	return calledAgain, ended
}

// A not_started result closes its call and counts toward the step's results: the model is called
// again at once and the turn ends with its final reply. The same check fails on a core that drops
// the result.
func TestNotStartedResultClosesItsCall(t *testing.T) {
	calledAgain, ended := endsAfterNotStarted(t, agentsession.Step)
	if !calledAgain {
		t.Error("the not_started result did not call the model again")
	}
	if !ended {
		t.Error("the turn did not end done after its final reply")
	}
	plantedCalled, plantedEnded := endsAfterNotStarted(t, stepDropsNotStarted)
	if plantedCalled || plantedEnded {
		t.Fatalf("the planted core that drops the result passes the check (called again %v, ended %v)",
			plantedCalled, plantedEnded)
	}
	t.Log("the result calls the model again and the turn ends; the planted core does neither")
}
