package record

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// Where claims go by task (a plan of several tasks), each agent named for its step's role runs in
// that name's claim (StepToken): of three tasks each with one implementer step and no key, named
// implementer, implementer-2 and implementer-3 (NameAgents), the three steps run in three claims,
// the first the implementer's own. Each is the claim the step runs on (PlanAgentClaim, the
// workflow's taskWorker) and ends in the name PlaceAgent gives the step's place, so the three
// readers name one claim. The fault: StepToken runs a step in its agent's claim only where the
// agent's name is its role's own, and gives implementer-2 and implementer-3 the implementer's
// claim, which another task's agent runs in.
func TestEachSecondAgentOfARoleRunsInItsNamesClaim(t *testing.T) {
	t.Parallel()
	const project, key = "legion", "LEGION-208"
	named := NameAgents(nil, threeImplementers, nil)
	stored := &StoredPlan{Tasks: []PlanTask{{Task: "a"}, {Task: "b"}, {Task: "c"}}, Steps: map[string][]PlanStep{}}
	for _, step := range named {
		stored.Steps[step.Task] = []PlanStep{step}
	}
	own, err := claim.NewToken(project, key, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	want := []claim.Token{own, "legion-legion-legion-208-implementer-2", "legion-legion-legion-208-implementer-3"}
	for i, step := range named {
		if !step.RunsInAgentClaim() {
			t.Errorf("task %s: RunsInAgentClaim of %s's step = false, want true: its name was given for its role", step.Task, step.Agent)
		}
		got, err := StepToken(project, key, step, true)
		if err != nil || got != want[i] {
			t.Fatalf("task %s: StepToken of %s's step = %q, %v; want %q", step.Task, step.Agent, got, err, want[i])
		}
		runs, ok, err := PlanAgentClaim(project, key, stored, step.Task, claim.RoleImplementer)
		if err != nil || !ok || runs != got {
			t.Errorf("task %s: PlanAgentClaim = %q, %t, %v; want %q, the claim StepToken answers", step.Task, runs, ok, err, got)
		}
		if _, agent, _ := got.Cut(); agent != PlaceAgent(step, true, true, phase.Implementing) {
			t.Errorf("task %s: PlaceAgent = %q, want %q, the name StepToken's claim ends in", step.Task, PlaceAgent(step, true, true, phase.Implementing), agent)
		}
	}
}

// Where claims do not go by task (a plan of one task, and a run with no plan rows, whose steps the
// workflow's stepToken reads no plan step for), every step but the owner's runs in its role's own
// claim, as the step's entry records it (the workflow's stepClaim) and PlaceAgent names it: a
// fresh plan of one task, whose agents are named for their roles, and a task that keeps
// implementer-2 from a version of several tasks among them. The owner's step runs in the issue's
// own architect's claim either way. A name given for another role than its step's runs in its
// role's own claim here, and only where claims go by task in its name's, the claim PlanAgentClaim
// names for it (placeClaim). The fault: StepToken reads no plan's count of tasks, and runs task b's
// step in implementer-2's claim while its entry names the implementer's.
func TestAStepRunsInItsRolesClaimWhereClaimsDoNotGoByTask(t *testing.T) {
	t.Parallel()
	const project, key = "legion", "LEGION-208"
	token := func(role claim.Role) claim.Token {
		t.Helper()
		token, err := claim.NewToken(project, key, role)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	fresh := NameAgents(nil, []PlanStep{
		{Task: "t", Position: 1, Role: "implementer"},
		{Task: "t", Position: 2, Role: "tester", AgentKey: "r"},
		{Task: "t", Position: 3, Role: "reviewer", AgentKey: "r"},
	}, nil)
	kept := PlanStep{Task: "b", Position: 1, Role: "implementer", Agent: "implementer-2"}
	for _, tc := range []struct {
		name string
		step PlanStep
		at   phase.Phase
		want claim.Token
	}{
		{"the implementer of a fresh plan of one task", fresh[0], phase.Implementing, token(claim.RoleImplementer)},
		{"key r's tester step", fresh[1], phase.Testing, token(claim.RoleTester)},
		{"key r's reviewer step, named tester", fresh[2], phase.Reviewing, token(claim.RoleReviewer)},
		{"task b's step, which keeps implementer-2", kept, phase.Implementing, token(claim.RoleImplementer)},
	} {
		got, err := StepToken(project, key, tc.step, false)
		if err != nil || got != tc.want {
			t.Errorf("%s: StepToken = %q, %v; want %q", tc.name, got, err, tc.want)
		}
		if _, agent, _ := got.Cut(); agent != PlaceAgent(tc.step, true, false, tc.at) {
			t.Errorf("%s: PlaceAgent = %q, want %q, the name StepToken's claim ends in", tc.name, PlaceAgent(tc.step, true, false, tc.at), agent)
		}
	}
	owner := PlanStep{Task: "b", Position: 2, Role: "acceptance", AgentKey: "owner"}
	for _, byTask := range []bool{false, true} {
		if got, err := StepToken(project, key, owner, byTask); err != nil || got != token(claim.RoleArchitect) {
			t.Errorf("the owner's step, by task %t: StepToken = %q, %v; want the architect's %q", byTask, got, err, token(claim.RoleArchitect))
		}
	}
	other := PlanStep{Task: "b", Position: 1, Role: "tester", Agent: "implementer-2"}
	if other.RunsInAgentClaim() {
		t.Errorf("RunsInAgentClaim of a tester step named implementer-2 = true, want false: the name was given for another role")
	}
	if got, err := StepToken(project, key, other, false); err != nil || got != token(claim.RoleTester) {
		t.Errorf("a tester step named implementer-2 where claims do not go by task: StepToken = %q, %v; want the tester's own %q", got, err, token(claim.RoleTester))
	}
	byTask := &StoredPlan{Tasks: []PlanTask{{Task: "a"}, {Task: "b"}}, Steps: map[string][]PlanStep{"b": {other}}}
	want, ok, err := PlanAgentClaim(project, key, byTask, "b", claim.RoleTester)
	if err != nil || !ok || want != "legion-legion-legion-208-implementer-2" {
		t.Fatalf("PlanAgentClaim of a tester step named implementer-2 where claims go by task = %q, %t, %v; want implementer-2's claim", want, ok, err)
	}
	if got, err := StepToken(project, key, other, true); err != nil || got != want {
		t.Errorf("a tester step named implementer-2 where claims go by task: StepToken = %q, %v; want %q, the claim PlanAgentClaim names", got, err, want)
	}
}
