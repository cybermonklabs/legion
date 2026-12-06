package record

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

// The task whose step a role's claim works is named by the claim's work, never by its role, its
// agent's name or its token (ClaimTaskOf). Tasks a and b each run an implementer's step, with the
// names NameAgents gives them: a's agent is named for the role, `implementer`, and b's, the second
// agent of the role, has no name, so both run on the role's own claim. That claim's work names b by
// the plan task it carries, or by the entry of b's phases row it was given, and names a by a's
// entry; a task the plan does not hold, an entry whose row runs no step, and work that names
// nothing name no task, though the role's own token ends in the name of a's agent. The claim of an
// agent of a key names the task of the step its agent runs, and nothing where it runs none. Where
// the work names nothing, the role's one held task, not stopped, is the claim's; two held, or a
// stopped one alone, name none. A run with no plan rows names no task.
//
// The fault it catches is the claim's task read from its agent's name (the reading of
// Issue.StepOfAgent with the role's own token), under which every row that names b, and the rows
// whose work names nothing, answer a.
func TestTheTaskOfAClaimIsWhatItsWorkNamesNeverItsAgentsName(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	implementer := claim.RoleImplementer
	own, err := claim.NewToken("legion", key, implementer)
	if err != nil {
		t.Fatal(err)
	}
	keyed, err := claim.AgentToken("legion", key, "k")
	if err != nil {
		t.Fatal(err)
	}
	named := NameAgents(nil, []PlanStep{
		{Issue: key, Task: "a", Position: 1, Role: string(implementer), Type: plan.TypeImplementation},
		{Issue: key, Task: "b", Position: 1, Role: string(implementer), Type: plan.TypeImplementation},
	}, nil)
	if named[0].Agent != claim.Agent(implementer) || named[1].Agent != "" {
		t.Fatalf("NameAgents named a's and b's implementers %q and %q, want %q and none: the premise of every row", named[0].Agent, named[1].Agent, implementer)
	}
	stepRow := func(step PlanStep, held bool) pods.RunningRow {
		return pods.RunningRow{Task: step.Task, Held: held, Kind: PlaceStep, Position: 1, Role: step.Role, Key: step.AgentKey,
			Agent: string(step.Agent), At: 1}
	}
	planOf := func(states map[string]TaskState, steps []PlanStep) *StoredPlan {
		stored := &StoredPlan{Steps: map[string][]PlanStep{}}
		for _, step := range steps {
			stored.Tasks = append(stored.Tasks, PlanTask{Issue: key, Task: step.Task, State: states[step.Task],
				Place: TaskPlace{Kind: PlaceStep, Position: 1}})
			stored.Steps[step.Task] = []PlanStep{step}
		}
		return stored
	}
	running := map[string]TaskState{"a": TaskRunning, "b": TaskRunning}
	issueOf := func(at phase.Phase, rows ...pods.RunningRow) Issue {
		issue := Issue{Key: key, Phase: at, Generation: 1}
		issue.Running = RunningOf(issue, true, rows)
		return issue
	}
	bothRun := issueOf(phase.Implementing, stepRow(named[0], false), stepRow(named[1], false))
	rows := []PhaseRow{
		{Issue: key, Role: implementer, Claim: own, Entry: 1, StepTask: "a", StepPlace: 1},
		{Issue: key, Role: implementer, Claim: own, Entry: 2, StepTask: "b", StepPlace: 1},
		{Issue: key, Role: claim.RoleReviewer, Entry: 3, StepTask: "a", StepPlace: 2},
		{Issue: key, Role: implementer, Claim: own, Entry: 4},
	}
	keyedSteps := []PlanStep{named[0], {Issue: key, Task: "b", Position: 1, Role: string(implementer), Type: plan.TypeImplementation,
		AgentKey: "k", Agent: "k"}}
	for _, tc := range []struct {
		name   string
		issue  Issue
		stored *StoredPlan
		work   ClaimWork
		want   string
	}{
		{"the role's own claim whose work names b", bothRun, planOf(running, named[:2]),
			ClaimWork{Role: implementer, Token: own, Task: "b"}, "b"},
		{"the role's own claim given b's entry", bothRun, planOf(running, named[:2]),
			ClaimWork{Role: implementer, Token: own, Entry: 2}, "b"},
		{"the role's own claim given a's entry", bothRun, planOf(running, named[:2]),
			ClaimWork{Role: implementer, Token: own, Entry: 1}, "a"},
		{"the plan task the work names decides before the entry", bothRun, planOf(running, named[:2]),
			ClaimWork{Role: implementer, Token: own, Task: "b", Entry: 1}, "b"},
		{"work that names a task the plan does not hold names none", bothRun, planOf(running, named[:2]),
			ClaimWork{Role: implementer, Token: own, Task: "z", Entry: 1}, ""},
		{"an entry whose row runs no step names none", bothRun, planOf(running, named[:2]),
			ClaimWork{Role: implementer, Token: own, Entry: 4}, ""},
		{"an entry of another role's row is not the claim's", bothRun, planOf(running, named[:2]),
			ClaimWork{Role: implementer, Token: own, Entry: 3}, ""},
		{"the role's own claim whose work names nothing names no task", bothRun, planOf(running, named[:2]),
			ClaimWork{Role: implementer, Token: own}, ""},
		{"a fact that carries its role alone names no task", bothRun, planOf(running, named[:2]),
			ClaimWork{Role: implementer}, ""},
		{"the claim of a keyed agent names the step its agent runs",
			issueOf(phase.Implementing, stepRow(keyedSteps[0], false), stepRow(keyedSteps[1], false)), planOf(running, keyedSteps),
			ClaimWork{Role: implementer, Token: keyed}, "b"},
		{"the claim of a keyed agent that runs no step names none, beside a held task of its role",
			issueOf(phase.Implementing, stepRow(named[0], true)), planOf(map[string]TaskState{"a": TaskHeld}, named[:1]),
			ClaimWork{Role: implementer, Token: keyed}, ""},
		{"work that names nothing is of the role's one held task",
			issueOf(phase.Implementing, stepRow(named[0], true), stepRow(named[1], false)),
			planOf(map[string]TaskState{"a": TaskHeld, "b": TaskRunning}, named[:2]),
			ClaimWork{Role: implementer, Token: own}, "a"},
		{"two held tasks of the role name none",
			issueOf(phase.Held, stepRow(named[0], true), stepRow(named[1], true)),
			planOf(map[string]TaskState{"a": TaskHeld, "b": TaskHeld}, named[:2]),
			ClaimWork{Role: implementer, Token: own}, ""},
		{"a stopped task of the role names none",
			issueOf(phase.Implementing, stepRow(named[1], false)),
			planOf(map[string]TaskState{"a": TaskStopped, "b": TaskRunning}, named[:2]),
			ClaimWork{Role: implementer, Token: own}, ""},
		{"a run with no plan rows names no task", issueOf(phase.Implementing), nil,
			ClaimWork{Role: implementer, Token: own, Task: "a", Entry: 1}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := ClaimTaskOf(tc.issue, tc.stored, rows, tc.work)
			if got.String() != tc.want || ok != (tc.want != "") {
				t.Fatalf("ClaimTaskOf(%+v) with the running steps %+v = %q (%t), want %q", tc.work, tc.issue.Running, got, ok, tc.want)
			}
		})
	}
}
