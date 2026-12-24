package workflow

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// If this test fails because it is brittle, delete it.
func TestTheHoldOfAStartAndTheFenceOfACompletionDecideOneAgentAlike(t *testing.T) {
	t.Parallel()
	shared, other := agentClaim(t, "LEGION-208", "shared"), agentClaim(t, "LEGION-208", "other")
	rows := func(tester, implementer claim.Token) []record.PhaseRow {
		return []record.PhaseRow{
			{Issue: "LEGION-208", Role: claim.RoleTester, Claim: tester, StepTask: "a", StepPlace: 2, Entry: 2},
			{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer, StepTask: "a", StepPlace: 1, Entry: 1},
		}
	}
	for _, tc := range []struct {
		name string
		key  string
		rows []record.PhaseRow
		want bool
	}{
		{"an issue key whose two rows name one claim", "LEGION-208", rows(shared, shared), true},
		{"an issue key whose two rows name two claims", "LEGION-208", rows(shared, other), false},
		{"a key that is no issue key, whose two rows name one claim", "legion-208", rows(shared, shared), false},
		{"a key that is no issue key, whose rows name no claim", "legion-208", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			issue := record.Issue{Key: tc.key, Project: "LEGION", Phase: phase.Testing, Generation: 1}
			issue.Running = record.RunningOf(record.PhaseCopy{Phase: issue.Phase}, true,
				[]pods.RunningRow{{Task: "a", Kind: record.PlaceStep, Position: 2, Role: string(claim.RoleTester), Agent: "shared", At: 2}})
			stored := &record.StoredPlan{Tasks: []record.PlanTask{{Task: "a", State: record.TaskRunning, Place: stepPlace(2)}},
				Steps: map[string][]record.PlanStep{"a": {
					{Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "shared"},
					{Task: "a", Position: 2, Role: "tester", Type: "testing", Agent: "shared"},
				}}}
			scope, _ := scopeOn(issue, stored, "a")
			runs := []record.Run{}
			if recordsSteps(issue) {
				records := taskRecordsAt(t, issue, stored, tc.rows)
				var err error
				runs, err = records.Runs(t.Context(), nil, []string{tc.key})
				if err != nil {
					t.Fatal(err)
				}
				var ok bool
				scope, ok = scopeOn(issue, records.plan, "a")
				if !ok {
					t.Fatal("the fixture lost task a")
				}
			}
			pr := record.PullRequest{Issue: tc.key, Task: "a", State: record.PullRequestOpen, HeadSHA: "head",
				MergeForward: &record.MergeForward{Head: "head", Role: claim.RoleImplementer, Phase: phase.Testing}}

			hold, holdErr := (&Engine{}).holdOf(context.Background(), nil, scope, pr, runs)
			fence, fenceErr := oneAgent(scope, runs, claim.RoleTester, claim.RoleImplementer)

			if holdErr != nil || fenceErr != nil {
				t.Fatalf("%s: the hold failed with %v and the fence with %v, want neither to fail", tc.name, holdErr, fenceErr)
			}
			if hold.worker != claim.RoleTester {
				t.Fatalf("%s: the hold names the %s as the worker held, want the tester", tc.name, hold.worker)
			}
			if hold.own != fence || fence != tc.want {
				t.Errorf("%s: the hold decides one agent on both steps %t and the fence %t, want both %t", tc.name, hold.own, fence, tc.want)
			}
		})
	}
}
