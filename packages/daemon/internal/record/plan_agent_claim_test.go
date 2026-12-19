package record

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

// A new start uses its stored plan name, however it is spelled, where the step is of its agent's
// own role, for one task and several tasks alike; a keyed agent's step of another role
// (PlanStep.OfAnotherRole, RunningRow.OfAnotherRole) and a row whose name is empty start on the
// role's own claim. Existing runs keep the full claim their start recorded, including a release
// before's run on the role's own claim and a run of a keyed agent's step of another role on its
// own name's claim: a later start's choice cannot change a stored run's worker.
func TestStepWorkerOfRunningMatchesTheClaimOfItsPlace(t *testing.T) {
	t.Parallel()
	const project, key = "legion", "LEGION-208"
	tx := runFixtureTx(t)
	for _, tc := range []struct {
		name         string
		row          pods.RunningRow
		steps        []PlanStep
		legacy, next claim.Agent
	}{
		{"role-owned", pods.RunningRow{Task: "b", Kind: PlaceStep, Position: 1, Role: "implementer", Agent: "implementer", At: 1},
			[]PlanStep{{Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"}}, "implementer", "implementer"},
		{"numbered", pods.RunningRow{Task: "b", Kind: PlaceStep, Position: 1, Role: "implementer", Agent: "implementer-2", At: 1},
			[]PlanStep{{Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"}}, "implementer-2", "implementer-2"},
		{"arbitrary keyed name", pods.RunningRow{Task: "b", Kind: PlaceStep, Position: 1, Role: "implementer", Key: "b", Agent: "impl-b", At: 1},
			[]PlanStep{{Task: "b", Position: 1, Role: "implementer", Type: "implementation", AgentKey: "b", Agent: "impl-b"}}, "implementer", "impl-b"},
		{"keyed step of another role", pods.RunningRow{Task: "b", Kind: PlaceStep, Position: 1, Role: "tester", Key: "a", Agent: "implementer-2", At: 1, OfAnotherRole: true},
			[]PlanStep{{Task: "b", Position: 1, Role: "tester", Type: "testing", AgentKey: "a", Agent: "implementer-2", OfAnotherRole: true}}, "implementer-2", "tester"},
		{"unnamed legacy plan starts new work on its role's own claim", pods.RunningRow{Task: "b", Kind: PlaceStep, Position: 1, Role: "tester", At: 1},
			[]PlanStep{{Task: "b", Position: 1, Role: "tester", Type: "testing"}}, "tester", "tester"},
		{"owner acceptance", pods.RunningRow{Task: "b", Kind: PlaceStep, Position: 1, Role: "acceptance", Key: "owner", At: 1},
			[]PlanStep{{Task: "b", Position: 1, Role: "acceptance", AgentKey: "owner"}}, "architect", "architect"},
		{"retro of the last implementation", pods.RunningRow{Task: "b", Kind: PlaceRetro, Role: "implementer", Agent: "implementer-2", At: 3},
			[]PlanStep{{Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
				{Task: "b", Position: 2, Role: "reviewer", Type: "review", Agent: "reviewer"},
				{Task: "b", Position: 3, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
				{Task: "b", Position: 4, Role: "tester", Type: "testing", Agent: "tester"}}, "implementer-2", "implementer-2"},
		{"retro of a keyed implementation", pods.RunningRow{Task: "b", Kind: PlaceRetro, Role: "implementer", Key: "b", Agent: "impl-b", At: 1},
			[]PlanStep{{Task: "b", Position: 1, Role: "implementer", Type: "implementation", AgentKey: "b", Agent: "impl-b"}}, "implementer", "impl-b"},
		{"owner retro without implementation", pods.RunningRow{Task: "b", Kind: PlaceRetro},
			[]PlanStep{{Task: "b", Position: 1, Role: "reviewer", Type: "review", Agent: "reviewer"}}, "architect", "architect"},
		{"merge ignores the carried implementation", pods.RunningRow{Task: "b", Kind: PlaceMerge, Role: "implementer", Key: "b", Agent: "impl-b", At: 1},
			[]PlanStep{{Task: "b", Position: 1, Role: "implementer", Type: "implementation", AgentKey: "b", Agent: "impl-b"}}, "merger", "merger"},
		{"deployment numbered same-role", pods.RunningRow{Task: "b", Kind: PlaceStep, Position: 1, Role: "checker", Key: "c", Agent: "checker-2", At: 1},
			[]PlanStep{{Task: "b", Position: 1, Role: "checker", Type: "testing", AgentKey: "c", Agent: "checker-2"}}, "checker-2", "checker-2"},
		{"deployment cross-role", pods.RunningRow{Task: "b", Kind: PlaceStep, Position: 1, Role: "critic", Key: "c", Agent: "checker", At: 1, OfAnotherRole: true},
			[]PlanStep{{Task: "b", Position: 1, Role: "critic", Type: "review", AgentKey: "c", Agent: "checker", OfAnotherRole: true}}, "checker", "critic"},
		{"deployment cross-role numbered", pods.RunningRow{Task: "b", Kind: PlaceStep, Position: 1, Role: "critic", Key: "c", Agent: "checker-2", At: 1, OfAnotherRole: true},
			[]PlanStep{{Task: "b", Position: 1, Role: "critic", Type: "review", AgentKey: "c", Agent: "checker-2", OfAnotherRole: true}}, "checker-2", "critic"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			step := stepOfRow(tc.row)
			planned, found := StepOfPlace(tc.steps, step.Place)
			role := step.Role
			if step.Place.Kind == PlaceRetro && OwnersRetro(tc.steps) {
				role = claim.RoleArchitect
			}
			entry, err := StepRunClaim(project, key, role, planned, found)
			want, tokenErr := claim.AgentToken(project, key, tc.next)
			must(t, tokenErr)
			if err != nil || entry != want {
				t.Fatalf("StepRunClaim = %s, %v, want %s", entry, err, want)
			}
			for _, name := range []claim.Agent{tc.legacy, tc.next} {
				if name == "" {
					continue
				}
				token, err := claim.AgentToken(project, key, name)
				must(t, err)
				run := start(t, tx, key, step.Place.StepPlace(step.Task), token, planGivenAt)
				end(t, tx, run.Ref)
				run.Role = role // The stored reference supplies the identity for this pure reader.
				selected, held := RunOfStep([]Run{run}, key, step)
				worker, ours := selected.ClaimOf(project)
				if !held || !ours || worker != token || selected.Ref != run.Ref {
					t.Fatalf("the step's run = %+v (held %t), claim %s (ours %t), want its recorded %s", selected, held, worker, ours, token)
				}
			}
		})
	}
}

// Empty claims are refused before a row is written. A recorded foreign claim is never replaced
// with a role's own claim. These cases include numbered workers, owner steps, retros and merges.
func TestStepWorkerOfRunningKeepsItsOwnRowsClaim(t *testing.T) {
	t.Parallel()
	const project, key = "legion", "LEGION-208"
	tx := runFixtureTx(t)
	for _, place := range []StepPlace{{Task: "b", Kind: PlaceStep, Place: 1}, {Task: "b", Kind: PlaceStep, Place: 2},
		{Task: "b", Kind: PlaceRetro}, {Task: "b", Kind: PlaceMerge}} {
		for _, token := range []claim.Token{"legion-legion-legion-208-recorded", "", "legion-other-legion-208-recorded"} {
			task := runTask(t, tx, key, 1, place.Task)
			before := runsOf(t, tx, key)
			run, err := NewStore().StartRun(t.Context(), tx, task, TaskPlace{Kind: place.Kind, Position: place.Place}, runStart(place, token, planGivenAt))
			if token == "" {
				if err == nil || !slices.Equal(runsOf(t, tx, key), before) {
					t.Fatalf("an empty claim changed runs or was accepted: %v", err)
				}
				continue
			}
			must(t, err)
			worker, ours := run.ClaimOf(project)
			want := token
			if token == "legion-other-legion-208-recorded" {
				want = ""
			}
			if worker != want || ours != (want != "") {
				t.Fatalf("the recorded %s gives %s (ours %t), want %s", token, worker, ours, want)
			}
			end(t, tx, run.Ref)
		}
	}
}

// Once a run exists, removing plan rows or changing their names cannot change its worker.
// A role with no stored open run has no worker, rather than a claim inferred from its role.
func TestStepWorkerOfRunningKeepsTheRecordedWorkerWithoutPlanRows(t *testing.T) {
	t.Parallel()
	tx := runFixtureTx(t)
	const key = "LEGION-208"
	for i, role := range []claim.Role{claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer,
		claim.RoleArchitect, claim.RoleImplementer, claim.RoleMerger} {
		run := openRun(t, tx, key, i+1, role, "legion-legion-legion-208-recorded-2")
		selected, found := runOfRole([]Run{run}, key, role)
		worker, err := RunWorker("legion", key, role, selected, found)
		if err != nil || worker != run.Claim {
			t.Fatalf("role %s read %s, %v, want its stored %s", role, worker, err, run.Claim)
		}
		if selected, found := runOfRole(nil, key, role); found || selected.Ref != (StepRef{}) {
			t.Fatalf("role %s with no run selected %+v", role, selected)
		}
	}
}

func TestStepWorkerOfRunningRefusesAnIssueThatNamesNoClaim(t *testing.T) {
	t.Parallel()
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleArchitect, claim.RoleMerger} {
		step := PlanStep{Task: "b", Position: 1, Role: string(role), Agent: "impl-b"}
		if token, err := StepRunClaim("legion", "not-a-key", role, step, true); err == nil || token != "" {
			t.Errorf("invalid issue gave claim %q, %v", token, err)
		}
	}
}
