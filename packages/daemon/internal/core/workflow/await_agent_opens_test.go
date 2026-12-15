package workflow_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

func TestAwaitAgentOpensBoundedStepObligation(t *testing.T) {
	const owner = "LEG-1/architect"
	const reviewer = "LEG-7/reviewer"
	line := []workflow.LineStep{
		{Phase: workflow.Planning, Role: workflow.Planner, Claim: "LEG-7/planner"},
		{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "LEG-7/implementer", Implements: true},
		{Phase: workflow.Testing, Role: workflow.Tester, Claim: "LEG-7/tester"},
		{Phase: workflow.Reviewing, Role: workflow.Reviewer, Claim: reviewer},
		{Phase: workflow.Retro, Role: workflow.Implementer, Claim: "LEG-7/implementer"},
		{Phase: workflow.Merging, Role: workflow.Merger, Claim: "LEG-7/merger"},
	}
	state := workflow.State{
		Issue: "LEG-7", Tree: "LEG-1", Generation: 3, Owner: owner,
		PullRequest: workflow.PullRequest{State: workflow.PullRequestOpen, Head: "h2"}, MovedAt: 100,
		Tasks: []workflow.Task{
			{ID: "a", Line: line, At: 3, State: workflow.TaskRunning},
			{ID: "m", At: 1, State: workflow.TaskRunning, Line: []workflow.LineStep{{Phase: workflow.Reviewing, Role: workflow.Reviewer, Claim: reviewer}}},
		},
		Runs: []workflow.Run{
			{Task: "a", Place: 1, Role: workflow.Planner, Claim: "LEG-7/planner", Entry: 1, Given: true},
			{Task: "a", Place: 2, Role: workflow.Implementer, Claim: "LEG-7/implementer", Entry: 1, Given: true},
			{Task: "a", Place: 3, Role: workflow.Tester, Claim: "LEG-7/tester", Entry: 1, Given: true},
		},
		Rows: []workflow.Row{
			{Task: "a", Place: 1, Role: workflow.Planner, Claim: "LEG-7/planner", Commit: "h0", Record: "rec-plan", Version: 1, Report: `{"head":"h0"}`, Session: "s-planner", Completed: 50},
			{Task: "a", Place: 2, Role: workflow.Implementer, Claim: "LEG-7/implementer", Commit: "h2", Record: "rec-impl", Version: 1, Report: `{"head":"h2","note":"done"}`, Session: "s-impl", Completed: 100},
		},
	}
	report := workflow.Report{Key: "tester-pass", Claim: "LEG-7/tester", Role: workflow.Tester, Task: "a", Generation: 3, Serving: 3, Entry: 1,
		Commit: "h2", Verdict: workflow.VerdictPass, Summary: "tests pass", Body: `{"head":"h2","verdict":"pass"}`, Write: workflow.WriteWritten,
		Record: "rec-test", Version: 1, Session: "s-tester"}
	next, effects := workflow.Step(state, workflow.NewReport(200, report))
	if next.Tasks[0].At != 4 || next.Tasks[0].Wait != workflow.WaitAgent {
		t.Fatalf("task a = %+v, want review waiting for its agent; effects = %+v", next.Tasks[0], effects)
	}
	var await bool
	var opens []core.Open
	for _, effect := range effects {
		if effect.Kind == workflow.EffectAwaitAgent && effect.Owe.Task == "a" && effect.Owe.Claim == reviewer {
			await = true
		}
		if effect.Kind == workflow.EffectOpen && effect.Open.Kind == workflow.ObligationStep {
			opens = append(opens, effect.Open)
		}
	}
	if !await {
		t.Fatalf("effects = %+v, want await_agent for task a and reviewer", effects)
	}
	if len(opens) != 1 {
		t.Fatalf("step opens = %d, want one bounded obligation for task a's waiting start; effects = %+v", len(opens), effects)
	}
	open := opens[0]
	if !strings.HasPrefix(open.Subject, "LEG-7/a/4/") || open.Owner != owner || (open.WorkLimit == "" && open.Until == 0) {
		t.Fatalf("step open = %+v, want task a at review, owner %q, and a nonzero bound", open, owner)
	}
}
