package api

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The completion route reads the task a completion completes by the one rule the workflow's
// handoff reads (record.CompletionTaskOf): a completion of the implementer's claim that names no
// task and serves no entry is of the plan's one task where it is of the role's own claim, and of no
// task where it is of a keyed agent's claim whose agent runs no step, or of a plan two of whose tasks
// merge, for either of which the handoff moves no task. A plan of a task b that needs a task a is of
// b, the one task that merges.
//
// The fault it catches is the route's own fallback: the plan's one task for any claim, and the task
// no task needs whatever count of tasks merges, under which a keyed agent's claim that runs no step
// completes the plan's one task and a plan whose two tasks merge completes b, though the handoff
// moves no task for either.
func TestTheRouteReadsTheTaskOfACompletionByTheHandoffsRule(t *testing.T) {
	const key = "LEGION-208"
	token := func(agent claim.Agent) claim.Token {
		t.Helper()
		token, err := claim.AgentToken("legion", key, agent)
		if err != nil {
			t.Fatalf("the claim of %s on %s: %v", agent, key, err)
		}
		return token
	}
	plan := func(tasks ...record.PlanTask) *record.StoredPlan {
		stored := &record.StoredPlan{Steps: map[string][]record.PlanStep{}}
		for _, task := range tasks {
			task.Issue, task.State = key, record.TaskRunning
			stored.Tasks = append(stored.Tasks, task)
			stored.Steps[task.Task] = []record.PlanStep{{Issue: key, Task: task.Task, Position: 1, Role: string(claim.RoleImplementer), Type: "implementation"}}
		}
		return stored
	}
	issue := record.Issue{Key: key, Phase: phase.Implementing, Generation: 1}
	for _, tc := range []struct {
		name   string
		stored *record.StoredPlan
		agent  claim.Agent
		// want is the task the completion completes, "" for none.
		want string
	}{
		{name: "the role's own claim on a plan of one task", stored: plan(record.PlanTask{Task: "a"}),
			agent: claim.Agent(claim.RoleImplementer), want: "a"},
		{name: "a keyed agent's claim that runs no step on a plan of one task", stored: plan(record.PlanTask{Task: "a"}),
			agent: "keyed"},
		{name: "the role's own claim on a plan whose task b needs a", stored: plan(record.PlanTask{Task: "a"}, record.PlanTask{Task: "b", Needs: []string{"a"}}),
			agent: claim.Agent(claim.RoleImplementer), want: "b"},
		{name: "the role's own claim on a plan whose two tasks merge", stored: plan(record.PlanTask{Task: "a", Merges: true}, record.PlanTask{Task: "b", Needs: []string{"a"}}),
			agent: claim.Agent(claim.RoleImplementer)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task, ok := completingTask(issue, tc.stored, nil, supervise.Claim{Role: claim.RoleImplementer, Token: token(tc.agent)})
			if got := task.Task; ok != (tc.want != "") || got != tc.want {
				t.Fatalf("the completion of %s's claim completes task %q (%t), want %q", tc.agent, got, ok, tc.want)
			}
			want, named := record.CompletionTaskOf(issue, tc.stored, nil, record.ClaimWork{Role: claim.RoleImplementer, Token: token(tc.agent)})
			if named != ok || want.String() != task.Task {
				t.Fatalf("the route completes task %q (%t) and the handoff's rule names %q (%t), want one answer", task.Task, ok, want, named)
			}
		})
	}
}
