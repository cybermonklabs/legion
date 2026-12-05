package record

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

// StepAgentClaim answers the same claim and ok as PlanAgentClaim over a step read from
// pods.RunningRow (stepOfRow): the step's agent token on a plan of several tasks, the role's own
// token for a step there the plan's write gave no name, which that step's entry records (the
// workflow's enter), and ok false on a plan of one task, a merge, a step of the key owner and an
// issue key that names no claim.
func TestStepAgentClaimMatchesPlanAgentClaim(t *testing.T) {
	t.Parallel()
	const project, key = "legion", "LEGION-208"
	stored := &StoredPlan{
		Tasks: []PlanTask{{Task: "a"}, {Task: "b"}},
		Steps: map[string][]PlanStep{
			"a": {{Task: "a", Position: 1, Role: "implementer", Agent: "impl-a"}},
			"b": {
				{Task: "b", Position: 1, Role: "implementer", Agent: "impl-b"},
				{Task: "b", Position: 2, Role: "acceptance", AgentKey: "owner"},
				{Task: "b", Position: 3, Role: "tester"},
			},
		},
	}
	oneTask := &StoredPlan{
		Tasks: []PlanTask{{Task: "a"}},
		Steps: map[string][]PlanStep{"a": stored.Steps["a"]},
	}
	for _, tc := range []struct {
		name   string
		key    string
		plan   *StoredPlan
		row    pods.RunningRow
		role   claim.Role
		want   claim.Token
		wantOK bool
	}{
		{
			name:   "task b's implementer on a plan of several tasks",
			key:    key,
			plan:   stored,
			row:    pods.RunningRow{Task: "b", Kind: PlaceStep, Position: 1, Role: "implementer", Agent: "impl-b", At: 1, ByTask: true},
			role:   claim.RoleImplementer,
			want:   "legion-legion-legion-208-impl-b",
			wantOK: true,
		},
		{
			name: "a plan of one task reads the role's row",
			key:  key,
			plan: oneTask,
			row:  pods.RunningRow{Task: "a", Kind: PlaceStep, Position: 1, Role: "implementer", Agent: "impl-a", At: 1, ByTask: false},
			role: claim.RoleImplementer,
		},
		{
			name: "a merge has no plan step and reads the role's row",
			key:  key,
			plan: stored,
			row:  pods.RunningRow{Task: "b", Kind: PlaceMerge, ByTask: true},
			role: claim.RoleMerger,
		},
		{
			name: "a step of the key owner has no agent name",
			key:  key,
			plan: stored,
			row:  pods.RunningRow{Task: "b", Kind: PlaceStep, Position: 2, Role: "acceptance", Key: "owner", At: 2, ByTask: true},
			role: claim.RoleArchitect,
		},
		{
			// A step the plan's write gave no name runs on its role's own claim, which its entry
			// records and its place's name (PlaceAgent) ends in. The role's phases row, which ok
			// false would send its reader to, names the claim of the role's newest entry, which on
			// a plan of several tasks can be another task's agent's.
			name:   "a step with no agent name runs on its role's own claim",
			key:    key,
			plan:   stored,
			row:    pods.RunningRow{Task: "b", Kind: PlaceStep, Position: 3, Role: "tester", At: 3, ByTask: true},
			role:   claim.RoleTester,
			want:   "legion-legion-legion-208-tester",
			wantOK: true,
		},
		{
			name: "an issue key that names no claim yields no token",
			key:  "not-a-key",
			plan: stored,
			row:  pods.RunningRow{Task: "b", Kind: PlaceStep, Position: 1, Role: "implementer", Agent: "impl-b", At: 1, ByTask: true},
			role: claim.RoleImplementer,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			step := stepOfRow(tc.row)
			gotStep, okStep, errStep := StepAgentClaim(project, tc.key, step)
			gotPlan, okPlan, errPlan := PlanAgentClaim(project, tc.key, tc.plan, tc.row.Task, tc.role)
			if errStep != nil || errPlan != nil {
				t.Fatalf("errors: StepAgentClaim=%v, PlanAgentClaim=%v", errStep, errPlan)
			}
			if gotStep != tc.want || okStep != tc.wantOK {
				t.Errorf("StepAgentClaim = (%q, %t), want (%q, %t)", gotStep, okStep, tc.want, tc.wantOK)
			}
			if gotStep != gotPlan || okStep != okPlan {
				t.Errorf("StepAgentClaim (%q, %t) != PlanAgentClaim (%q, %t)", gotStep, okStep, gotPlan, okPlan)
			}
		})
	}
	// A run with no plan rows builds RunningStep with ClaimsByTask false, so StepAgentClaim yields ok false.
	noPlan := RunningOf(Issue{Key: key, Phase: phase.Implementing}, false, nil)
	if len(noPlan) != 1 {
		t.Fatalf("no-plan RunningOf = %+v, want 1 step", noPlan)
	}
	if got, ok, err := StepAgentClaim(project, key, noPlan[0]); err != nil || ok || got != "" {
		t.Fatalf("StepAgentClaim on no-plan step = (%q, %t, %v), want (\"\", false, nil)", got, ok, err)
	}
}
