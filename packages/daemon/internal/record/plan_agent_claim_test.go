package record

import (
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

// A running step without its own row resolves the claim its entry will record, in both task-count
// modes. The row of another task or place, and a cleared row's claim, must not supply its worker.
// Controls: ignoring RunsAsAgent fails numbered and keyed rows; reading Agent fails single-task
// cross-role and unnamed rows; treating an empty name as the implementer fails owner retros.
func TestStepWorkerOfRunningMatchesTheClaimOfItsPlace(t *testing.T) {
	t.Parallel()
	const project, key = "legion", "LEGION-208"
	for _, tc := range []struct {
		name             string
		row              pods.RunningRow
		steps            []PlanStep
		single, multiple claim.Agent
	}{
		{
			name:   "role-owned",
			row:    pods.RunningRow{Task: "b", Kind: PlaceStep, Position: 1, Role: "implementer", Agent: "implementer", At: 1},
			steps:  []PlanStep{{Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"}},
			single: "implementer", multiple: "implementer",
		},
		{
			name:   "numbered",
			row:    pods.RunningRow{Task: "b", Kind: PlaceStep, Position: 1, Role: "implementer", Agent: "implementer-2", At: 1},
			steps:  []PlanStep{{Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"}},
			single: "implementer-2", multiple: "implementer-2",
		},
		{
			name:   "keyed name outside the role",
			row:    pods.RunningRow{Task: "b", Kind: PlaceStep, Position: 1, Role: "implementer", Key: "b", Agent: "impl-b", At: 1},
			steps:  []PlanStep{{Task: "b", Position: 1, Role: "implementer", Type: "implementation", AgentKey: "b", Agent: "impl-b"}},
			single: "implementer", multiple: "impl-b",
		},
		{
			name:   "keyed cross-role numbered name",
			row:    pods.RunningRow{Task: "b", Kind: PlaceStep, Position: 1, Role: "tester", Key: "a", Agent: "implementer-2", At: 1},
			steps:  []PlanStep{{Task: "b", Position: 1, Role: "tester", Type: "testing", AgentKey: "a", Agent: "implementer-2"}},
			single: "tester", multiple: "implementer-2",
		},
		{
			name:   "unnamed legacy",
			row:    pods.RunningRow{Task: "b", Kind: PlaceStep, Position: 1, Role: "tester", At: 1},
			steps:  []PlanStep{{Task: "b", Position: 1, Role: "tester", Type: "testing"}},
			single: "tester", multiple: "tester",
		},
		{
			name:   "owner acceptance",
			row:    pods.RunningRow{Task: "b", Kind: PlaceStep, Position: 1, Role: "acceptance", Key: "owner", At: 1},
			steps:  []PlanStep{{Task: "b", Position: 1, Role: "acceptance", AgentKey: "owner"}},
			single: "architect", multiple: "architect",
		},
		{
			name: "retro of the last implementation step",
			row:  pods.RunningRow{Task: "b", Kind: PlaceRetro, Role: "implementer", Agent: "implementer-2", At: 3},
			steps: []PlanStep{
				{Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
				{Task: "b", Position: 2, Role: "reviewer", Type: "review", Agent: "reviewer"},
				{Task: "b", Position: 3, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
				{Task: "b", Position: 4, Role: "tester", Type: "testing", Agent: "tester"},
			},
			single: "implementer-2", multiple: "implementer-2",
		},
		{
			name:   "retro of a keyed implementation step",
			row:    pods.RunningRow{Task: "b", Kind: PlaceRetro, Role: "implementer", Key: "b", Agent: "impl-b", At: 1},
			steps:  []PlanStep{{Task: "b", Position: 1, Role: "implementer", Type: "implementation", AgentKey: "b", Agent: "impl-b"}},
			single: "implementer", multiple: "impl-b",
		},
		{
			name:   "owner retro without implementation",
			row:    pods.RunningRow{Task: "b", Kind: PlaceRetro},
			steps:  []PlanStep{{Task: "b", Position: 1, Role: "reviewer", Type: "review", Agent: "reviewer"}},
			single: "architect", multiple: "architect",
		},
		{
			name:   "merge ignores the carried implementation step",
			row:    pods.RunningRow{Task: "b", Kind: PlaceMerge, Role: "implementer", Key: "b", Agent: "impl-b", At: 1},
			steps:  []PlanStep{{Task: "b", Position: 1, Role: "implementer", Type: "implementation", AgentKey: "b", Agent: "impl-b"}},
			single: "merger", multiple: "merger",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, count := range []int{1, 2} {
				t.Run(fmt.Sprintf("%d tasks", count), func(t *testing.T) {
					stored := &StoredPlan{Tasks: []PlanTask{{Task: "b"}}, Steps: map[string][]PlanStep{"b": tc.steps}}
					if count == 2 {
						stored.Tasks = append([]PlanTask{{Task: "a"}}, stored.Tasks...)
					}
					byTask := ClaimsByTask(stored)
					row := tc.row
					row.ByTask = byTask
					running := stepOfRow(row)
					wantName := tc.single
					if byTask {
						wantName = tc.multiple
					}
					want := claim.Token("legion-legion-legion-208-" + string(wantName))
					plannedStep, planned := StepOfPlace(tc.steps, running.Place)
					entryRole := running.Role
					// Entry writers resolve this owner guard before PlaceClaim, as StepWorkerAt does.
					if running.Place.Kind == PlaceRetro && OwnersRetro(tc.steps) {
						entryRole = claim.RoleArchitect
					}
					entry, err := PlaceClaim(project, key, entryRole, plannedStep, planned, byTask, "")
					if err != nil || entry != want {
						t.Fatalf("PlaceClaim = %q, %v; want %q", entry, err, want)
					}
					for _, missing := range []struct {
						name string
						rows []PhaseRow
					}{
						{"no rows", nil},
						{"another task of this role", []PhaseRow{{Role: running.Role, StepTask: "a", StepPlace: running.Place.Position, Claim: "legion-legion-legion-208-other", Entry: 99}}},
						{"another place of this task", []PhaseRow{{Role: running.Role, StepTask: "b", StepPlace: running.Place.Position + 10, Claim: "legion-legion-legion-208-other", Entry: 99}}},
						{"cleared row with a stale claim", []PhaseRow{{Role: running.Role, Claim: "legion-legion-legion-208-other", Entry: 99}}},
						{"another role at this place", []PhaseRow{{Role: claim.RolePlanner, StepTask: "b", StepPlace: running.Place.Position, Claim: "legion-legion-legion-208-planner", Entry: 99}}},
					} {
						t.Run(missing.name, func(t *testing.T) {
							ownRow, found := StepRowOf(missing.rows, running.Role, running.Task, running.Place.Position)
							if found == RowOfTheStep {
								t.Fatal("fixture unexpectedly has the step's own row")
							}
							worker, err := StepWorkerAt(project, key, running.Role, ownRow, found, running.Place, tc.steps, byTask, "")
							if err != nil || worker != want {
								t.Errorf("StepWorkerAt = %q, %v; want entry's claim %q", worker, err, want)
							}
							got, err := StepWorkerOfRunning(project, key, running, missing.rows)
							if err != nil || got != entry || got != worker {
								t.Errorf("StepWorkerOfRunning = %q, %v; want PlaceClaim %q and StepWorkerAt %q", got, err, entry, worker)
							}
						})
					}
				})
			}
		})
	}
}

// Existing step rows stay authoritative in both modes, even where the plan would choose another
// claim. Control: always building the claim from RunsAsAgent ignores the row's named claim; using
// the role's row now selects another task's newer entry instead of this task's row.
func TestStepWorkerOfRunningKeepsItsOwnRowsClaim(t *testing.T) {
	t.Parallel()
	const project, key = "legion", "LEGION-208"
	for _, byTask := range []bool{false, true} {
		for _, tc := range []struct {
			name  string
			row   pods.RunningRow
			steps []PlanStep
		}{
			{"numbered step", pods.RunningRow{Task: "b", Kind: PlaceStep, Position: 1, Role: "implementer", Agent: "implementer-2", At: 1},
				[]PlanStep{{Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"}}},
			{"owner acceptance", pods.RunningRow{Task: "b", Kind: PlaceStep, Position: 1, Role: "acceptance", Key: "owner", At: 1},
				[]PlanStep{{Task: "b", Position: 1, Role: "acceptance", AgentKey: "owner"}}},
			{"owner retro", pods.RunningRow{Task: "b", Kind: PlaceRetro},
				[]PlanStep{{Task: "b", Position: 1, Role: "reviewer", Type: "review", Agent: "reviewer"}}},
			{"merge", pods.RunningRow{Task: "b", Kind: PlaceMerge, Role: "implementer", Agent: "implementer-2", At: 1},
				[]PlanStep{{Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"}}},
		} {
			t.Run(fmt.Sprintf("%s byTask %t", tc.name, byTask), func(t *testing.T) {
				row := tc.row
				row.ByTask = byTask
				running := stepOfRow(row)
				for _, held := range []struct {
					name  string
					claim claim.Token
					want  claim.Token
				}{
					{"named claim", "legion-legion-legion-208-recorded", "legion-legion-legion-208-recorded"},
					{"unnamed legacy row", "", claim.Token("legion-legion-legion-208-" + string(running.Role))},
					{"another project's claim", "legion-other-legion-208-recorded", claim.Token("legion-legion-legion-208-" + string(running.Role))},
				} {
					t.Run(held.name, func(t *testing.T) {
						rows := []PhaseRow{
							{Role: running.Role, StepTask: "a", StepPlace: running.Place.Position, Claim: "legion-legion-legion-208-other", Entry: 99},
							{Role: running.Role, StepTask: running.Task, StepPlace: running.Place.Position, Claim: held.claim, Entry: 1},
						}
						ownRow, found := StepRowOf(rows, running.Role, running.Task, running.Place.Position)
						if found != RowOfTheStep {
							t.Fatalf("StepRowOf found %d, want the step's own row", found)
						}
						worker, err := StepWorkerAt(project, key, running.Role, ownRow, found, running.Place, tc.steps, byTask, "")
						if err != nil || worker != held.want {
							t.Errorf("StepWorkerAt = %q, %v; want %q", worker, err, held.want)
						}
						got, err := StepWorkerOfRunning(project, key, running, rows)
						if err != nil || got != held.want || got != worker {
							t.Errorf("StepWorkerOfRunning = %q, %v; want %q, StepWorkerAt %q", got, err, held.want, worker)
						}
					})
				}
			})
		}
	}
}

// A run with no plan rows reads its role's row now, even when that row names a planned task and
// numbered claim from earlier work. RunningOf's synthesized default task does not select a row.
// Without a recorded step claim, the role's own token remains the worker, including the
// implementer's retro and the architect's acceptance.
// Controls: using StepRowOf alone loses task a's claim; falling back to the role's row only when
// StepRowOf misses still selects an older default row instead of the role's newest row.
func TestStepWorkerOfRunningKeepsTheRecordedWorkerWithoutPlanRows(t *testing.T) {
	t.Parallel()
	const project, key = "legion", "LEGION-208"
	for _, at := range []phase.Phase{phase.Planning, phase.Implementing, phase.Testing, phase.Reviewing, phase.Accepting, phase.Retro, phase.Merging} {
		t.Run(string(at), func(t *testing.T) {
			running := RunningOf(Issue{Key: key, Phase: at}, false, nil)
			if len(running) != 1 {
				t.Fatalf("RunningOf without plan rows = %+v, want one step", running)
			}
			step := running[0]
			own := claim.Token("legion-legion-legion-208-" + string(phase.RoleFor(at)))
			numbered := claim.Token(string(own) + "-2")
			entry, err := PlaceClaim(project, key, step.Role, PlanStep{}, false, false, "")
			if err != nil || entry != own {
				t.Fatalf("PlaceClaim before an unplanned entry = %q, %v; want the role's own %q", entry, err, own)
			}
			for _, tc := range []struct {
				name string
				rows []PhaseRow
				want claim.Token
			}{
				{"no rows", nil, own},
				{"cleared row", []PhaseRow{{Role: step.Role, Claim: numbered, Entry: 99}}, own},
				{"recorded numbered worker on task a", []PhaseRow{
					{Role: step.Role, StepTask: "a", StepPlace: 2, Claim: numbered, Entry: 99},
				}, numbered},
				{"newer task a row beside an older default row", []PhaseRow{
					{Role: step.Role, StepTask: step.Task, StepPlace: step.Place.Position, Claim: own, Entry: 1},
					{Role: step.Role, StepTask: "a", StepPlace: 2, Claim: numbered, Entry: 99},
				}, numbered},
			} {
				t.Run(tc.name, func(t *testing.T) {
					row, place, found := RoleRowAt(tc.rows, step.Role, "", step.Place, nil, false, at)
					if found != RowNow {
						t.Fatalf("RoleRowAt without plan rows found %d, want RowNow", found)
					}
					worker, err := StepWorkerAt(project, key, step.Role, row, found, place, nil, false, "")
					if err != nil || worker != tc.want {
						t.Errorf("StepWorkerAt = %q, %v; want %q", worker, err, tc.want)
					}
					got, err := StepWorkerOfRunning(project, key, step, tc.rows)
					if err != nil || got != tc.want || got != worker {
						t.Errorf("StepWorkerOfRunning = %q, %v; want recorded worker %q and StepWorkerAt %q", got, err, tc.want, worker)
					}
				})
			}
		})
	}
}

// An invalid issue key cannot produce a claim through any of the direct claim readers.
// Control: swallowing token construction errors would answer an empty claim without an error.
func TestStepWorkerOfRunningRefusesAnIssueThatNamesNoClaim(t *testing.T) {
	t.Parallel()
	step := PlanStep{Task: "b", Position: 1, Role: "implementer", Agent: "impl-b"}
	for _, byTask := range []bool{false, true} {
		running := stepOfRow(pods.RunningRow{Task: "b", Kind: PlaceStep, Position: 1, Role: step.Role, Agent: string(step.Agent), At: 1, ByTask: byTask})
		if got, err := StepWorkerOfRunning("legion", "not-a-key", running, nil); err == nil || got != "" {
			t.Errorf("StepWorkerOfRunning(byTask %t) = %q, %v; want no token and an error", byTask, got, err)
		}
		if got, err := PlaceClaim("legion", "not-a-key", running.Role, step, true, byTask, ""); err == nil || got != "" {
			t.Errorf("PlaceClaim(byTask %t) = %q, %v; want no token and an error", byTask, got, err)
		}
		row, found := StepRowOf(nil, running.Role, running.Task, running.Place.Position)
		if got, err := StepWorkerAt("legion", "not-a-key", running.Role, row, found, running.Place, []PlanStep{step}, byTask, ""); err == nil || got != "" {
			t.Errorf("StepWorkerAt(byTask %t) = %q, %v; want no token and an error", byTask, got, err)
		}
	}
}
