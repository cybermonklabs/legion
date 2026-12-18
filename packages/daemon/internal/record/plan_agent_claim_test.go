package record

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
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

// The plan and running-step projections must choose the same claims. impl-k's stored claim
// fixes its implementer role even when an earlier task now gives its key a tester step.
// builder has not started, so its first planned step supplies its role; rev-x has only review.
// Controls: restoring the spelling rule collapses b/c/d onto role claims; ignoring claim
// ownership swaps a/b; marking every step same-role wrongly starts a/e on their stored names.
func TestAStepOfAnotherRoleThanTheRoleItsAgentFirstStartedOnStartsOnThatRolesClaim(t *testing.T) {
	t.Parallel()
	tx := runFixtureTx(t)
	ctx := t.Context()
	const key = "LEGION-213"
	issue := issueFixture(key)
	issue.Generation = 1
	must(t, writeIssue(ctx, tx, NewStore(), issue))
	v := PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
	var tasks []PlanTask
	for _, id := range []string{"a", "b", "c", "d", "e"} {
		tasks = append(tasks, PlanTask{Issue: key, Generation: 1, Task: id, PlanVersion: 1, BlockText: "Do " + id + ".", State: TaskRunning,
			Place: TaskPlace{Kind: PlaceStep, Position: 1}})
	}
	must(t, NewStore().PutPlan(ctx, tx, v, tasks, []PlanStep{
		{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "tester", Type: "testing", AgentKey: "k", Agent: "impl-k"},
		{Issue: key, Generation: 1, Task: "b", Position: 1, Role: "implementer", Type: "implementation", AgentKey: "k", Agent: "impl-k"},
		{Issue: key, Generation: 1, Task: "c", Position: 1, Role: "reviewer", Type: "review", AgentKey: "r", Agent: "rev-x"},
		{Issue: key, Generation: 1, Task: "d", Position: 1, Role: "implementer", Type: "implementation", AgentKey: "q", Agent: "builder"},
		{Issue: key, Generation: 1, Task: "e", Position: 1, Role: "tester", Type: "testing", AgentKey: "q", Agent: "builder"},
	}))
	implK, err := claim.AgentToken("legion", key, "impl-k")
	must(t, err)
	_, err = tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'legion', $2, $2, $3, 1, 'ses-k', '/sessions/k.jsonl', 'idle', 0, 0, 0, 0)`,
		string(implK), key, string(claim.RoleImplementer))
	must(t, err)
	want := map[string]struct {
		another      bool
		agent, claim claim.Agent
	}{
		"a": {true, "impl-k", "tester"}, "b": {false, "impl-k", "impl-k"}, "c": {false, "rev-x", "rev-x"},
		"d": {false, "builder", "builder"}, "e": {true, "builder", "tester"},
	}

	stored := readPlan(t, tx, key, 1)
	for task, wanted := range want {
		step := stored.Steps[task][0]
		if step.OfAnotherRole != wanted.another {
			t.Errorf("the plan read marks task %s's step of another role %t, want %t", task, step.OfAnotherRole, wanted.another)
		}
		token, err := StepRunClaim("legion", key, claim.Role(step.Role), step, true)
		if wantToken, tokenErr := claim.AgentToken("legion", key, wanted.claim); err != nil || tokenErr != nil || token != wantToken {
			t.Errorf("the start of task %s's step runs on %s (%v), want %s", task, token, err, wantToken)
		}
	}
	rows, planned, err := readStepRows(ctx, tx, runningStepsSQL, "the running steps", issue)
	must(t, err)
	running := RunningOf(PhaseCopy{Phase: phase.Implementing}, planned, rows)
	if len(rows) != len(want) || len(running) != len(want) {
		t.Fatalf("the running rows of %s = %+v and its running steps %+v, want one of each task", key, rows, running)
	}
	for i, step := range running {
		wanted := want[step.Task]
		if rows[i].OfAnotherRole != wanted.another || step.Agent != wanted.agent || step.RunsAsAgent != wanted.claim {
			t.Errorf("task %s's running row is of another role %t and its step names the agents (%q, %q), want %t, (%q, %q)",
				step.Task, rows[i].OfAnotherRole, step.Agent, step.RunsAsAgent, wanted.another, wanted.agent, wanted.claim)
		}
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
