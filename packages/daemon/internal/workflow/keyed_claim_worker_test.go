package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// keyedWorkerIssue is LEGION-209 of a plan of one task standing at its tester's step, step 2: of
// key key, whose agent the plan names agent (record.NameAgents gives key a of `implementer:a
// tester:a` the name implementer), or of no key, whose agent is the tester. No phases row stands for
// the step yet, so its worker is the claim its agent runs as (record.StepWorkerOfRunning).
func keyedWorkerIssue(key, agent string) pods.StepStanding {
	return pods.StepStanding{Phase: phase.Testing, Planned: true, Running: []pods.RunningRow{
		{Task: "a", Kind: "step", Position: 2, Role: string(claim.RoleTester), Key: key, Agent: agent, At: 2},
	}}
}

const (
	keyedWorker  = claim.Token("legion-legion-legion-209-implementer")
	testersOwn   = claim.Token("legion-legion-legion-209-tester")
	keyedServing = 3
)

// In a plan of one task, the phase reminder of key a's claim holds the pod while the claim works the
// tester's step of key a, though the claim still holds the implementer's role: its step's start
// gives it the tester's role only when that start runs. The tester's own claim works no step there.
// The contrast is a tester's step of no key, which the tester's own claim works and key a's claim
// does not.
//
// The fault it catches is the gate a plan of one task read before keys ran across roles: a claim
// works a step only where its role is the step's (its control: `(idleClaimsByTask(view) ||
// step.Role == c.Role) &&` back in idlePhaseOpenOn's test, under which key a's claim works no step
// and its case fails while the contrast passes).
func TestAPhaseReminderOfAKeyedClaimHoldsTheStepOfAnotherRoleInAPlanOfOneTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		key   string
		agent string
		claim pods.IdleClaim
		want  bool
	}{
		{"key a's claim, still the implementer's, on the tester's step of key a", "a", "implementer",
			pods.IdleClaim{Token: keyedWorker, Role: claim.RoleImplementer, ServingGeneration: keyedServing}, true},
		{"the tester's own claim beside the tester's step of key a", "a", "implementer",
			pods.IdleClaim{Token: testersOwn, Role: claim.RoleTester, ServingGeneration: keyedServing}, false},
		{"contrast: the tester's own claim on the tester's step of no key", "", "tester",
			pods.IdleClaim{Token: testersOwn, Role: claim.RoleTester, ServingGeneration: keyedServing}, true},
		{"contrast: the implementer's claim beside the tester's step of no key", "", "tester",
			pods.IdleClaim{Token: keyedWorker, Role: claim.RoleImplementer, ServingGeneration: keyedServing}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			view := pods.IdleView{Issue: "LEGION-209", Project: "legion", Generation: keyedServing, StepStanding: keyedWorkerIssue(tc.key, tc.agent)}
			if got := idlePhaseOpen(view, IdleOpenSteps(view), tc.claim); got != tc.want {
				t.Errorf("idlePhaseOpen of %s = %t, want %t", tc.claim.Token, got, tc.want)
			}
		})
	}
}

// In a plan of one task, key a's claim is the worker of the tester's step of key a, whatever role
// the claim holds now, so the report of stranded claims (Stranded, strandedStep) weighs it as that
// step's worker, and a start of testing brings it back. The tester's own claim works no step there.
// The contrast is a tester's step of no key, whose worker is the tester's own claim.
//
// The fault it catches is the gate a plan of one task read before keys ran across roles (its
// control: `step.Role == c.Role &&` back in worksItsRolesStep's test for an issue whose claims do
// not go by task, under which key a's claim works no step and its case fails while the contrast
// passes).
func TestAKeyedClaimWorksTheStepOfAnotherRoleInAPlanOfOneTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		key   string
		agent string
		claim supervise.Claim
		want  bool
	}{
		{"key a's claim, still the implementer's, on the tester's step of key a", "a", "implementer",
			supervise.Claim{Token: keyedWorker, Project: "legion", Issue: "LEGION-209", Role: claim.RoleImplementer}, true},
		{"the tester's own claim beside the tester's step of key a", "a", "implementer",
			supervise.Claim{Token: testersOwn, Project: "legion", Issue: "LEGION-209", Role: claim.RoleTester}, false},
		{"contrast: the tester's own claim on the tester's step of no key", "", "tester",
			supervise.Claim{Token: testersOwn, Project: "legion", Issue: "LEGION-209", Role: claim.RoleTester}, true},
		{"contrast: the implementer's claim beside the tester's step of no key", "", "tester",
			supervise.Claim{Token: keyedWorker, Project: "legion", Issue: "LEGION-209", Role: claim.RoleImplementer}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issue := record.IssueStanding("LEGION-209", keyedWorkerIssue(tc.key, tc.agent))
			if issue.ClaimsByTask || len(issue.Running) != 1 {
				t.Fatalf("premise: the issue reads %+v, want one running step of a plan of one task", issue)
			}
			if got := worksItsRolesStep(tc.claim, issue.Running[0], nil); got != tc.want {
				t.Errorf("worksItsRolesStep of %s = %t, want %t", tc.claim.Token, got, tc.want)
			}
		})
	}
}
