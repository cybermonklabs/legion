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

// A new start and every reader of that stored run agree, with one task or several. Reports from
// another task do not change the worker. Empty legacy plan names are covered by the record's
// TestStepWorkerOfRunningMatchesTheClaimOfItsPlace: they cannot start new work, but keep a run.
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
		{"cross-role keyed", []string{"tester:x"}, []claim.Agent{"implementer-2"}, stepPlace(1), claim.RoleTester, "implementer-2"},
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
					plannedStep, planned := stepOf(s.walk, tc.place)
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
		plannedStep, planned := stepOf(s.walk, stepPlace(1))
		future, err := record.StepRunClaim(s.issue.Project, s.issue.Key, claim.RoleImplementer, plannedStep, planned)
		if err == nil && future != agentClaim(t, root.Key, "impl-x") {
			t.Fatalf("a future start names %s, want the stored plan's impl-x", future)
		}
		return err
	})
}
