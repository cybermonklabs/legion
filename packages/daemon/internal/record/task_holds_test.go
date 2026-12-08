package record

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A task queued for the claim of a step of a join holds while that step runs. The steps of
// `tester+reviewer` stand at testing, the phase of the join's first step, so the issue stays in it
// after one of them has reported (PlanTask.JoinReported), and the step that reported is no running
// step: a task still queued for its claim, one a provider error took back among them, is the work
// it reported and holds no longer, while the other step's task holds. The claim is read to its
// step by its agent (RunningStep.RunsAsAgent, StepOfClaimAgent), so a task of a second agent of the
// tester's role holds nothing while only the role's own tester runs. A task of a role no join
// takes holds as PhaseHolds says, whatever runs beside it, and so does a task of no issue, of
// another phase or of another run.
//
// The fault it catches is a task judged by the phase alone (its control: TaskHolds as PhaseHolds),
// under which the tester whose pass the join holds is sent its testing task again on the ladder.
func TestATaskOfAJoinsStepHoldsOnlyWhileItsStepRuns(t *testing.T) {
	t.Parallel()
	at := TaskPlace{Kind: PlaceStep, Position: 3}
	step := func(role claim.Role) RunningStep {
		return RunningStep{Task: "default", Place: at, Role: role, Phase: phase.Testing, Agent: claim.Agent(role), RunsAsAgent: claim.Agent(role)}
	}
	token := func(agent claim.Agent) claim.Token {
		t.Helper()
		token, err := claim.AgentToken("legion", "LEGION-208", agent)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	issue := func(running ...RunningStep) *Issue {
		return &Issue{Key: "LEGION-208", Phase: phase.Testing, Generation: 2, Running: running}
	}
	tester, reviewer := step(claim.RoleTester), step(claim.RoleReviewer)
	for _, tc := range []struct {
		name       string
		issue      *Issue
		role       claim.Role
		token      claim.Token
		queuedFor  phase.Phase
		generation uint64
		want       bool
	}{
		{name: "the tester's task while both steps run", issue: issue(tester, reviewer), role: claim.RoleTester, token: token("tester"), queuedFor: phase.Testing, generation: 2, want: true},
		{name: "the reviewer's task while both steps run", issue: issue(tester, reviewer), role: claim.RoleReviewer, token: token("reviewer"), queuedFor: phase.Testing, generation: 2, want: true},
		{name: "the tester's task once its step reported", issue: issue(reviewer), role: claim.RoleTester, token: token("tester"), queuedFor: phase.Testing, generation: 2, want: false},
		{name: "the reviewer's task while only its step runs", issue: issue(reviewer), role: claim.RoleReviewer, token: token("reviewer"), queuedFor: phase.Testing, generation: 2, want: true},
		{name: "the reviewer's task once its step reported", issue: issue(tester), role: claim.RoleReviewer, token: token("reviewer"), queuedFor: phase.Testing, generation: 2, want: false},
		{name: "the tester's task while only its step runs", issue: issue(tester), role: claim.RoleTester, token: token("tester"), queuedFor: phase.Testing, generation: 2, want: true},
		{name: "the tester's task of a fact that names no claim", issue: issue(tester), role: claim.RoleTester, queuedFor: phase.Testing, generation: 2, want: true},
		{name: "a second tester agent's task while only the role's own tester runs", issue: issue(tester), role: claim.RoleTester, token: token("tester-2"), queuedFor: phase.Testing, generation: 2, want: false},
		{name: "a task of a role no join takes", issue: issue(reviewer), role: claim.RoleImplementer, token: token("implementer"), queuedFor: phase.Testing, generation: 2, want: true},
		{name: "a task of the phase the issue has left", issue: issue(tester, reviewer), role: claim.RoleTester, token: token("tester"), queuedFor: phase.Implementing, generation: 2, want: false},
		{name: "a task of another run", issue: issue(tester, reviewer), role: claim.RoleTester, token: token("tester"), queuedFor: phase.Testing, generation: 1, want: false},
		{name: "a task of no run", issue: issue(tester, reviewer), role: claim.RoleTester, token: token("tester"), queuedFor: phase.Testing, generation: 0, want: true},
		{name: "a task of an issue the record does not hold", issue: nil, role: claim.RoleTester, token: token("tester"), queuedFor: phase.Testing, generation: 2, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := TaskHolds(tc.issue, tc.role, tc.token, tc.queuedFor, tc.generation); got != tc.want {
				t.Fatalf("TaskHolds of %s's task for %s on run %d = %t, want %t", tc.role, tc.queuedFor, tc.generation, got, tc.want)
			}
		})
	}
}
