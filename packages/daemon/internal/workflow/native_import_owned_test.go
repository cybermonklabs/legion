package workflow

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

type nativeImportStage int

const (
	noNativeImport nativeImportStage = iota
	stagedForNativeImport
	importedByNativeImport
	stagedAtAnEarlierGeneration
)

var nativeImportCases = []struct {
	name  string
	stage nativeImportStage
}{
	{name: "an issue the upgrade staged for the native import", stage: stagedForNativeImport},
	{name: "an issue the native import imported", stage: importedByNativeImport},
	{name: "an issue whose import row names an earlier generation", stage: stagedAtAnEarlierGeneration},
	{name: "control: an issue with no import row", stage: noNativeImport},
}

func stageNativeImport(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, stage nativeImportStage) {
	t.Helper()
	if stage == noNativeImport {
		return
	}
	importGeneration := int64(generation)
	if stage == stagedAtAnEarlierGeneration {
		if generation == 0 {
			t.Fatalf("%s stands at generation 0, so no import row can name an earlier one", key)
		}
		importGeneration--
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
			values ($1, 'LEGION', gen_random_uuid(), $2, '[]', '{}')`, key, importGeneration); err != nil {
			return err
		}
		if stage != importedByNativeImport {
			return nil
		}
		_, err := tx.Exec(t.Context(), `update task_workflow_imports set payload = '{}', imported_at = now(),
			receipt = jsonb_build_object('import_id', import_id) where issue = $1`, key)
		return err
	})
}

// Review 6566709761 of #17649: a fact that wrote only the title of an issue the upgrade staged ended its legacy join
// wait and started the positional step. No settle ends a legacy join wait now, whether the native import owns the
// issue or not, so the fact writes the title and leaves the wait and the step as they were.
func TestAFactThatWritesOnlyTheTitleOfAnIssueTheNativeImportOwnsStartsNoCarriedTask(t *testing.T) {
	t.Parallel()
	for _, tc := range nativeImportCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := legacyImplementerStart(t)
			key := f.issue.Key
			stageNativeImport(t, f.pool, key, f.issue.Generation, tc.stage)

			stored := issueOf(t, f.pool, f.engine, key)
			applyFacts(t, f.pool, f.engine)("renamed", intake.DispatchIssue{Key: key, ResolvedRepo: stored.Repo, Seq: stored.LastDispatchSeq + 1,
				Type: "issue.updated", Status: stored.DispatchStatus, Title: "the renamed root", Rank: stored.Rank,
				Priority: stored.Priority, Resolved: stored.Resolved, HandedOver: stored.HandedOver, TodoMoveSeq: stored.TodoMoveSeq})

			if got := issueOf(t, f.pool, f.engine, key); got.Title != "the renamed root" {
				t.Fatalf("%s after the fact = %+v, want the fact's title: the fact wrote nothing, so no settle ran", key, got)
			}
			assertWaits(t, tasksOf(t, f.pool, f.engine, key), "d", stepPlace(1), record.StepWaitJoin)
			assertNothingStarted(t, f.pool, key, "d", stepPlace(1))
			if starts := startsOfTask(t, f.pool, key, claim.RoleImplementer, "d"); len(starts) != 0 {
				t.Fatalf("the implementer starts of d after the title fact = %+v, want none: no settle ends a legacy join wait", starts)
			}
		})
	}
}

func legacyImplementerStart(t *testing.T) *attestationFixture {
	t.Helper()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"implementer"}, agents: []claim.Agent{"impl-d"}, needs: []string{"a"}, state: record.TaskWaiting})
	issueOf(t, f.pool, f.engine, f.issue.Key)
	seedLegacyImplementerJoinWait(t, f)
	return f
}

// A report from the worker of a task that holds a legacy join wait reaches the positional core, which ends the wait
// when it moves the task on (passAttested). An issue with a task_workflow_imports row belongs to the native import, so
// the report leaves the wait, the issue's starts and its review decisions as they were.
func TestAReportOfATaskInALegacyJoinWaitOfAnIssueTheNativeImportOwnsEndsNoWait(t *testing.T) {
	t.Parallel()
	for _, tc := range nativeImportCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := movedBackImplementerInJoinWait(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)}, "a")
			key := f.issue.Key
			stageNativeImport(t, f.pool, key, f.issue.Generation, tc.stage)
			starts := startsOfIssue(t, f.pool, key)

			report := completedBy(t, key, claim.RoleImplementer, "impl-d", "d", "")
			report.Generation = f.issue.Generation
			report.Entry = taskRoleRun(t, f.pool, f.engine, key, "d", claim.RoleImplementer).Entry.Entry
			result := complete(t, f.pool, f.engine, "d-implemented", report)

			assertOwnedIssueKept(t, f, tc.stage, starts, "d's implementer's report", result)
		})
	}
}

// A report that moves another task of the issue on settles the issue, and the settle hands the engine's starts to the
// positional core (awaitAgent), which ends the wait of a task whose start it takes. An issue with a
// task_workflow_imports row belongs to the native import, so the report leaves the legacy join wait of the other
// task, the issue's starts and its review decisions as they were.
func TestAReportBesideATaskInALegacyJoinWaitOfAnIssueTheNativeImportOwnsEndsNoWait(t *testing.T) {
	t.Parallel()
	for _, tc := range nativeImportCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := movedBackImplementerInJoinWait(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)})
			key := f.issue.Key
			stageNativeImport(t, f.pool, key, f.issue.Generation, tc.stage)
			starts := startsOfIssue(t, f.pool, key)

			result := f.complete("a", claim.RoleImplementer, "impl-a", "", "a-implemented")

			assertOwnedIssueKept(t, f, tc.stage, starts, "a's implementer's report", result)
		})
	}
}

func seedLegacyImplementerJoinWait(t *testing.T, f *attestationFixture) {
	t.Helper()
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		ctx, key, gen, store := t.Context(), f.issue.Key, f.issue.Generation, f.engine.store
		if err := store.MoveTask(ctx, tx, storedTaskID(t, tx, store, key, gen, "d"), stepPlace(1), record.TaskRunning); err != nil {
			return err
		}
		if _, err := recordtest.SeedLegacyJoinWait(ctx, tx, key, gen, "d", stepClock); err != nil {
			return err
		}
		return store.KeepWaitedStart(ctx, tx, key, gen, "d",
			record.WaitedStart{StepWaitFrom: phase.Reviewing, StartMovedBack: true, StartTask: legacyImplementationBrief})
	})
	standAsRows(t, f.pool, f.issue.Key)
}

func movedBackImplementerInJoinWait(t *testing.T, a planTask, needs ...string) *attestationFixture {
	t.Helper()
	f := newAttestationFixture(t, a, planTask{id: "d", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"impl-d", "rev-d"},
		needs: needs, state: record.TaskWaiting})
	pr := f.pulls["d"]
	pr.DismissedReviewIDs = []int64{42}
	seedPR(t, f.pool, pr)
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		return f.engine.store.PutPhase(t.Context(), tx, record.PhaseRow{Issue: f.issue.Key, Role: claim.RoleReviewer, StepTask: "d", StepPlace: 2,
			Decision: &record.ReviewDecision{State: "changes_requested", ReviewID: 42, Head: pr.HeadSHA, Person: true}})
	})
	seedLegacyImplementerJoinWait(t, f)
	assertWaits(t, tasksOf(t, f.pool, f.engine, f.issue.Key), "d", stepPlace(1), record.StepWaitJoin)
	if row := reviewerRowOf(t, f.pool, f.issue.Key, "d"); row.StepPlace != 2 || row.Decision == nil || row.Decision.ReviewID != 42 {
		t.Fatalf("setup: d's reviewer at step 2 holds %s, want the dismissed request 42", joinWaitDecision(row))
	}
	return f
}

func startsOfIssue(t *testing.T, pool *pgxpool.Pool, key string) int {
	t.Helper()
	return len(superviseRowsOf(t, pool, key, "start"))
}

func assertOwnedIssueKept(t *testing.T, f *attestationFixture, stage nativeImportStage, starts int, what string, result intake.Result) {
	t.Helper()
	key := f.issue.Key
	tasks := tasksOf(t, f.pool, f.engine, key)
	d, row, now := tasks["d"], reviewerRowOf(t, f.pool, key, "d"), startsOfIssue(t, f.pool, key)
	t.Logf("after %s: a = %s at %+v; d = %s at %+v waiting for %q; d's reviewer holds %s; %d starts queued, %d before; the refusal %+v",
		what, tasks["a"].State, tasks["a"].Place, d.State, d.Place, d.StepWait, joinWaitDecision(row), now, starts, result.Refusal)
	if stage == noNativeImport {
		if d.StepWait == record.StepWaitJoin {
			t.Fatalf("d after %s still waits for its join at %+v (refusal %+v), want the wait ended: the control shows what the report "+
				"does to an issue the positional workflow owns", what, d.Place, result.Refusal)
		}
		return
	}
	assertWaits(t, tasks, "d", stepPlace(1), record.StepWaitJoin)
	assertNothingStarted(t, f.pool, key, "d", stepPlace(1))
	if now != starts {
		t.Fatalf("%s queued %d starts of %s, want none: the native import owns the issue", what, now-starts, key)
	}
	if decision := row.Decision; row.StepPlace != 2 || decision == nil || decision.ReviewID != 42 || decision.State != "changes_requested" {
		t.Fatalf("d's reviewer after %s holds %s at step %d, want request 42 as the upgrade left it: the native import owns %s",
			what, joinWaitDecision(row), row.StepPlace, key)
	}
}

// The boot hands back a start the deployment refused for a lost model (handBackRefusedStarts) only for an issue the
// positional workflow still owns. An issue with a task_workflow_imports row belongs to the native import, whatever
// generation the row names.
func TestTheBootHandsBackNoRefusedStartOfAnIssueTheNativeImportOwns(t *testing.T) {
	t.Parallel()
	for _, tc := range nativeImportCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := listingModels("m-a", "m-b")
			root, refused := refusedCheckerAtStep2(t, pool)
			stageNativeImport(t, pool, root.Key, root.Generation, tc.stage)

			rebooted(t, pool)
			applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: 1})

			if tc.stage == noNativeImport {
				assertRefusedStartHandedBack(t, pool, engine, root.Key, refused, root.Generation)
				return
			}
			if starts := roleStartsOf(t, pool, root.Key, deploymentChecker); len(starts) != 0 {
				t.Fatalf("the boot handed back %d checker starts of %s (%+v), want none: the native import owns the issue", len(starts), root.Key, starts)
			}
			assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskRunning, stepPlace(2))
			if errors := startErrorsOf(t, pool, root.Key); !slices.Equal(errors, []string{checkerRefused(2)}) {
				t.Fatalf("the start errors of %s after the boot = %q, want the refusal as the upgrade left it", root.Key, errors)
			}
		})
	}
}

// The boot stops a task whose step's model the deployment no longer lists (stopLostRoles) only for an issue the
// positional workflow still owns. An issue with a task_workflow_imports row belongs to the native import, whatever
// generation the row names.
func TestTheBootStopsNoTaskOfAnIssueTheNativeImportOwns(t *testing.T) {
	t.Parallel()
	for _, tc := range nativeImportCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := lostChecker()
			root := checkerAtStep2(t, pool)
			loseCheckersModel(t, pool, root.Key)
			seedTreeLifecycle(t, pool, root.Key)
			stageNativeImport(t, pool, root.Key, root.Generation, tc.stage)

			applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: 1})

			task := taskOf(t, pool, engine, root.Key)
			stops := superviseRequests(t, pool, "step_stop")[root.Key+"/"+string(deploymentChecker)]
			told := rolesOf(noticesOf(t, pool, root.Key, "task-stopped"))
			if tc.stage == noNativeImport {
				if why := lostCheckerWhy(2); task.State != record.TaskStopped || task.StoppedReason != why || stops != 1 ||
					!slices.Equal(told, []claim.Role{deploymentChecker}) {
					t.Fatalf("task a after the boot = %s (%q), with %d step_stop rows and task-stopped notices naming %v; "+
						"want stopped with %q, one step_stop and one notice naming the checker", task.State, task.StoppedReason, stops, told, why)
				}
				return
			}
			if task.State != record.TaskRunning || task.StoppedReason != "" || task.Place != stepPlace(2) || stops != 0 || len(told) != 0 {
				t.Fatalf("task a after the boot = %s (%q) at %+v, with %d step_stop rows and task-stopped notices naming %v; "+
					"want running at step 2 with no stop and no notice: the native import owns %s", task.State, task.StoppedReason, task.Place, stops, told, root.Key)
			}
		})
	}
}
