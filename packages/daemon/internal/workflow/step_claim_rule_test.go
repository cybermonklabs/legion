package workflow

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A new start and every reader agree who works the step. The plan selects the stored claim
// name across roles, except for the owner and for migrated steps with no stored name.
func TestEveryReaderOfAStepsClaimAnswersOneToken(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		steps  []string
		agents []claim.Agent
		place  record.TaskPlace
		role   claim.Role
		want   claim.Agent
	}{
		{"role-owned", []string{"implementer"}, []claim.Agent{"implementer"}, stepPlace(1), claim.RoleImplementer, "implementer"},
		{"numbered", []string{"implementer"}, []claim.Agent{"implementer-2"}, stepPlace(1), claim.RoleImplementer, "implementer-2"},
		{"keyed", []string{"implementer:x"}, []claim.Agent{"impl-x"}, stepPlace(1), claim.RoleImplementer, "impl-x"},
		{"keyed, another role's numbered name", []string{"tester:x"}, []claim.Agent{"implementer-2"}, stepPlace(1), claim.RoleTester, "implementer-2"},
		{"keyed step of another role", []string{"implementer:x", "tester:x"}, []claim.Agent{"impl-x", "impl-x"}, stepPlace(2), claim.RoleTester, "impl-x"},
		{"owner acceptance", []string{"acceptance:owner"}, []claim.Agent{""}, stepPlace(1), claim.RoleArchitect, "architect"},
		{"keyed retro", []string{"implementer:x", "reviewer"}, []claim.Agent{"impl-x", "reviewer"}, record.TaskPlace{Kind: record.PlaceRetro}, claim.RoleImplementer, "impl-x"},
		{"owner retro", []string{"reviewer"}, []claim.Agent{"reviewer"}, record.TaskPlace{Kind: record.PlaceRetro}, claim.RoleArchitect, "architect"},
	} {
		for _, count := range []int{1, 2} {
			t.Run(fmt.Sprintf("%s/%d tasks", tc.name, count), func(t *testing.T) {
				pool := migratedPool(t)
				engine := stepEngine(nil)
				root := stepRoot(t, pool, phase.Implementing)
				tasks := []planTask{{id: "a", steps: tc.steps, agents: tc.agents, state: record.TaskRunning, place: tc.place}}
				if count == 2 {
					tasks = append(tasks, planTask{id: "b", steps: []string{"reviewer"}, agents: []claim.Agent{"reviewer-2"},
						needs: []string{"a"}, state: record.TaskWaiting})
				}
				seedTasks(t, pool, root.Key, root.Generation, tasks...)
				seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: tc.role, Claim: agentClaim(t, root.Key, "other"),
					StepTask: "b", StepPlace: 1, Entry: 99})
				want := agentClaim(t, root.Key, tc.want)
				onTask(t, pool, engine, root.Key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
					runs, err := engine.store.OpenRuns(ctx, tx, []string{root.Key})
					if err != nil {
						return err
					}
					step := record.RunningStep{Task: "a", Place: tc.place, Role: tc.role}
					run, found := record.RunOfStep(runs, root.Key, step)
					if !found || run.Ref != s.run {
						t.Fatalf("task a's scope has %+v and its stored run is %+v (found %t)", s.run, run, found)
					}
					plannedStep, planned := s.walk.stepAt(tc.place)
					started, err := record.StepRunClaim(s.issue.Project, s.issue.Key, tc.role, plannedStep, planned)
					if err != nil {
						return err
					}
					worker, err := engine.taskWorkerOf(ctx, tx, s, tc.role)
					if err != nil {
						return err
					}
					outside, err := StepWorker("legion", root.Key, step, runs)
					if err != nil {
						return err
					}
					entry, err := entryWorker(s, tc.role, run)
					if err != nil {
						return err
					}
					for reader, got := range map[string]claim.Token{"start": started, "task": worker, "running step": outside, "entry": entry} {
						if got != want {
							t.Errorf("%s reads %s, want %s", reader, got, want)
						}
					}
					return nil
				})
			})
		}
	}
}

// A release-before run can name a different claim than a future start. Neither a matching report
// nor another task's newer report can change that run's worker or mint a replacement identity.
func TestAStoredRunKeepsItsClaimWhenThePlanAndReportsNameOthers(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation, planTask{id: "a", steps: []string{"implementer:x"}, agents: []claim.Agent{"impl-x"},
		state: record.TaskRunning, place: stepPlace(1)})
	own := agentClaim(t, root.Key, "own-worker")
	run := seedRunAt(t, pool, root.Key, root.Generation, stepPlace(1).StepPlace("a"), own, record.RunEntry{Entry: 1}, stepClock, true)
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, StepTask: "a", StepPlace: 1,
		Claim: agentClaim(t, root.Key, "report-worker"), Entry: 99})
	onTask(t, pool, engine, root.Key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		worker, err := engine.taskWorkerOf(ctx, tx, s, claim.RoleImplementer)
		if err != nil {
			return err
		}
		if worker != own || s.run != run.Ref {
			t.Fatalf("the stored run became %+v on %s, want %+v on %s", s.run, worker, run.Ref, own)
		}
		plannedStep, planned := s.walk.stepAt(stepPlace(1))
		future, err := record.StepRunClaim(s.issue.Project, s.issue.Key, claim.RoleImplementer, plannedStep, planned)
		if err == nil && future != agentClaim(t, root.Key, "impl-x") {
			t.Fatalf("a future start names %s, want the stored plan's impl-x", future)
		}
		return err
	})
}

<<<<<<< HEAD
// A key retains its claim when the next step uses another role, even where its claim's name
// matches a configured role. An unrelated task still starts on its own claim.
func TestAKeyRetainsItsClaimWhenTheStepChangesRole(t *testing.T) {
||||||| merged common ancestors
// Reservation comes from the engine's deployment, not the roles present in this plan. Both
// tasks must start independently, and tester:k keeps its logical name without taking that
// other role's canonical claim. Control: dropping configured reservations starts checker on
// the tester's work, while restoring the broad spelling rule breaks arbitrary-name cases above.
func TestARetainedConfiguredRoleNameStartsOnItsStepsOwnClaim(t *testing.T) {
=======
func TestOnlyBuiltInRoleNamesAreReservedForAnIssue(t *testing.T) {
>>>>>>> b1118023d0dfbe5caf20db192dcf60da7b524cf3
	t.Parallel()
	for _, tc := range []struct {
		retained claim.Agent
		want     claim.Agent
	}{
		{retained: "implementer", want: "tester"},
		{retained: "checker", want: "checker"},
	} {
		t.Run(string(tc.retained), func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "a", steps: []string{"tester:k"}, agents: []claim.Agent{tc.retained}, state: record.TaskWaiting},
				planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskWaiting},
				planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"reviewer"}, needs: []string{"a", "b"}, state: record.TaskWaiting})

			firstStep(t, pool, engine, root.Key)

			testerStarts := roleStartsOf(t, pool, root.Key, claim.RoleTester)
			workStarts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer)
			if len(testerStarts) != 1 || len(workStarts) != 1 {
				t.Fatalf("tester/implementer starts = %+v/%+v; want both tasks started", testerStarts, workStarts)
			}
			tester := startClaim(t, root.Key, testerStarts[0])
			worker := startClaim(t, root.Key, workStarts[0])
<<<<<<< HEAD
			if tester != agentClaim(t, root.Key, claim.Agent(reserved)) || tester == worker {
				t.Fatalf("tester/implementer claims = %s/%s; want the tester on its retained claim %s and a different implementer",
					tester, worker, reserved)
||||||| merged common ancestors
			if tester != agentClaim(t, root.Key, "tester") || tester == agentClaim(t, root.Key, claim.Agent(reserved)) || tester == worker {
				t.Fatalf("tester/implementer claims = %s/%s; want the tester's own claim and distinct roles, never %s",
					tester, worker, reserved)
=======
			if want := agentClaim(t, root.Key, tc.want); tester != want || tester == worker {
				t.Fatalf("tester/implementer claims = %s/%s; want tester on %s and a separate implementer claim", tester, worker, want)
>>>>>>> b1118023d0dfbe5caf20db192dcf60da7b524cf3
			}
			tasks := tasksOf(t, pool, engine, root.Key)
			assertWaits(t, tasks, "a", stepPlace(1), record.StepWaitNone)
			assertWaits(t, tasks, "b", stepPlace(1), record.StepWaitNone)
		})
	}
}
