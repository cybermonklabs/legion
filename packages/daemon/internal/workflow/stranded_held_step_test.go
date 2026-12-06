package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The start that would wake a claim whose own step is held names the phase the issue stands in,
// not the phase the step runs as (strandedStep: record.Issue.HoldsStep), as a held task's start
// does. So a failed tester whose own step of task a is held beside b at its retro is no stranded
// claim while a start of the tester for a, queued at the phase the issue stands in, will wake it;
// and it is stranded while the only queued start names the step's own phase, testing.
//
// The fault it catches is strandedStep reading a held step at its own phase (its control: the
// branch `if issue.HoldsStep(step) { return issue.Phase, true, nil }` taken out, under which both
// rows that name a's held step fail).
func TestAStrandedClaimWhoseOwnStepIsHeldIsWokenByAStartAtTheIssuesPhase(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	issue := strandedIssue(key, key, phase.Held)
	issue.Hold = &record.Hold{From: phase.Testing}
	issue.Running = record.RunningOf(issue, true, []pods.RunningRow{
		{Task: "a", Held: true, Kind: record.PlaceStep, Position: 2, Role: string(claim.RoleTester), At: 2, Agent: "tester-a"},
		{Task: "b", Kind: record.PlaceRetro, Role: string(claim.RoleImplementer), At: 1, Agent: "impl-b"},
	})
	tester := strandedClaim(t, key, key, claim.RoleTester, supervise.StateFailed)
	startAt := func(at phase.Phase) []record.QueuedSupervise {
		return []record.QueuedSupervise{{ID: 7, Request: record.SuperviseRequest{Op: "start", Role: claim.RoleTester, Phase: at, PlanTask: "a"}}}
	}
	for _, tc := range []struct {
		name   string
		queued []record.QueuedSupervise
		want   bool
	}{
		{"a held at its tester's step beside b at its retro, a start of a's tester queued at held: it wakes the tester", startAt(phase.Held), false},
		{"a held at its tester's step beside b at its retro, the only start queued at testing: the tester is stranded", startAt(phase.Testing), true},
		{"a held at its tester's step beside b at its retro, no start queued: the tester is stranded", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := &strandedStore{issues: []record.Issue{issue}, slots: slotsOf(key), claims: map[claim.Token]supervise.Claim{tester.Token: tester},
				queued: map[claim.Token][]record.QueuedSupervise{tester.Token: tc.queued}, plans: map[string]*record.StoredPlan{key: nil}}
			got, err := Stranded(t.Context(), nil, s, "LEGION", nil, []supervise.Claim{tester}, nil, strandedNow)
			if err != nil {
				t.Fatalf("Stranded: %v", err)
			}
			if stranded := len(got) == 1; stranded != tc.want {
				t.Fatalf("the failed tester of %s held from testing, its own step held beside b's retro, with the queued starts %+v, is stranded %t, want %t",
					key, tc.queued, stranded, tc.want)
			}
		})
	}
}
