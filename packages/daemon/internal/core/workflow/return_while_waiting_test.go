package workflow_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

// A failing report on a task that waits for attestation returns the task to its implementing step.
// The return ends the wait: the task stands at the return place, with no wait, owed there only.
func TestReturnWhileWaitingForAttestationOwesTheReturnPlaceOnly(t *testing.T) {
	line := []workflow.LineStep{
		{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "i", Implements: true},
		{Phase: workflow.Testing, Role: workflow.Tester, Claim: "t"},
	}
	state := workflow.State{
		Issue: "L-7", Tree: "L-1", Generation: 3, Owner: "L-1/architect", Attests: true,
		PullRequest: workflow.PullRequest{State: workflow.PullRequestOpen, Head: "h2"},
		Tasks: []workflow.Task{
			{ID: "a", Line: line, At: 2, State: workflow.TaskRunning, Wait: workflow.WaitAttestation},
		},
		Runs: []workflow.Run{
			{Task: "a", Place: 1, Role: workflow.Implementer, Claim: "i", Entry: 1, Given: true},
			{Task: "a", Place: 2, Role: workflow.Tester, Claim: "t", Entry: 1, Given: true},
		},
	}
	report := workflow.Report{Key: "tester-1", Claim: "t", Role: workflow.Tester, Task: "a", Generation: 3, Serving: 3,
		Entry: 1, Commit: "h2", Verdict: workflow.VerdictFail, Body: "{}", Write: workflow.WriteWritten,
		Record: "rec", Version: 1, Session: "s"}

	next, effects := workflow.Step(state, workflow.NewReport(200, report))

	task := next.Tasks[0]
	if task.At != 1 || task.Wait != "" {
		t.Errorf("task a stands at %d with wait %q, want the return place 1 with no wait; effects = %+v",
			task.At, task.Wait, effects)
	}
	for _, owed := range next.Owed {
		if owed.Task == "a" && owed.Place != 1 {
			t.Errorf("task a is owed at place %d (%s), want it owed at the return place 1 only; owed = %+v",
				owed.Place, owed.Role, next.Owed)
		}
	}
}
