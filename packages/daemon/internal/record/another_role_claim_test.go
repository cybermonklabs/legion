package record_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	. "github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// The plan and running-step projections must choose the same claims. impl-k's stored claim
// fixes its implementer role even when an earlier task now gives its key a tester step.
// builder has not started, so its first planned step supplies its role; rev-x has only review.
// Controls: restoring the spelling rule collapses b/c/d onto role claims; ignoring claim
// ownership swaps a/b; marking every step same-role wrongly starts a/e on their stored names.
func TestAStepOfAnotherRoleThanTheRoleItsAgentFirstStartedOnStartsOnThatRolesClaim(t *testing.T) {
	t.Parallel()
	tx := runFixtureTx(t)
	ctx := t.Context()
	const key = "LEGION-213"
	issue := issueFixture(key)
	issue.Generation = 1
	must(t, recordtest.WriteIssue(ctx, tx, NewStore(), issue))
	v := PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
	var tasks []PlanTask
	for _, id := range []string{"a", "b", "c", "d", "e"} {
		tasks = append(tasks, PlanTask{Issue: key, Generation: 1, Task: id, PlanVersion: 1, BlockText: "Do " + id + ".", State: TaskRunning,
			Place: TaskPlace{Kind: PlaceStep, Position: 1}})
	}
	seedPlan(t, tx, v, tasks, []PlanStep{
		{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "tester", Type: "testing", AgentKey: "k", Agent: "impl-k"},
		{Issue: key, Generation: 1, Task: "b", Position: 1, Role: "implementer", Type: "implementation", AgentKey: "k", Agent: "impl-k"},
		{Issue: key, Generation: 1, Task: "c", Position: 1, Role: "reviewer", Type: "review", AgentKey: "r", Agent: "rev-x"},
		{Issue: key, Generation: 1, Task: "d", Position: 1, Role: "implementer", Type: "implementation", AgentKey: "q", Agent: "builder"},
		{Issue: key, Generation: 1, Task: "e", Position: 1, Role: "tester", Type: "testing", AgentKey: "q", Agent: "builder"},
	})
	implK, err := claim.AgentToken("legion", key, "impl-k")
	must(t, err)
	_, err = tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'legion', $2, $2, $3, 1, 'ses-k', '/sessions/k.jsonl', 'idle', 0, 0, 0, 0)`,
		string(implK), key, string(claim.RoleImplementer))
	must(t, err)
	want := map[string]struct {
		another      bool
		agent, claim claim.Agent
	}{
		"a": {true, "impl-k", "tester"}, "b": {false, "impl-k", "impl-k"}, "c": {false, "rev-x", "rev-x"},
		"d": {false, "builder", "builder"}, "e": {true, "builder", "tester"},
	}

	stored := readPlan(t, tx, key, 1)
	for task, wanted := range want {
		step := stored.Steps[task][0]
		if step.OfAnotherRole != wanted.another {
			t.Errorf("the plan read marks task %s's step of another role %t, want %t", task, step.OfAnotherRole, wanted.another)
		}
		token, err := StepRunClaim("legion", key, claim.Role(step.Role), step, true)
		if wantToken, tokenErr := claim.AgentToken("legion", key, wanted.claim); err != nil || tokenErr != nil || token != wantToken {
			t.Errorf("the start of task %s's step runs on %s (%v), want %s", task, token, err, wantToken)
		}
	}
	rows, planned, err := readRunningRows(ctx, tx, issue)
	must(t, err)
	running := RunningOf(PhaseCopy{Phase: phase.Implementing}, planned, rows)
	if len(rows) != len(want) || len(running) != len(want) {
		t.Fatalf("the running rows of %s = %+v and its running steps %+v, want one of each task", key, rows, running)
	}
	for i, step := range running {
		wanted := want[step.Task]
		if rows[i].OfAnotherRole != wanted.another || step.Agent != wanted.agent || step.RunsAsAgent != wanted.claim {
			t.Errorf("task %s's running row is of another role %t and its step names the agents (%q, %q), want %t, (%q, %q)",
				step.Task, rows[i].OfAnotherRole, step.Agent, step.RunsAsAgent, wanted.another, wanted.agent, wanted.claim)
		}
	}
}
