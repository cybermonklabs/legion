package workflow

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
)

type nativeImportStage int

const (
	noNativeImport nativeImportStage = iota
	stagedForNativeImport
	importedByNativeImport
	stagedAtAnEarlierGeneration
	stagedForAnotherProject
)

var nativeImportCases = []struct {
	name  string
	stage nativeImportStage
}{
	{name: "an issue the upgrade staged for the native import", stage: stagedForNativeImport},
	{name: "an issue the native import imported", stage: importedByNativeImport},
	{name: "an issue whose import row names an earlier generation", stage: stagedAtAnEarlierGeneration},
	{name: "control: an issue with no import row", stage: noNativeImport},
	{name: "control: an import row of the same key in another project", stage: stagedForAnotherProject},
}

func (stage nativeImportStage) positional() bool {
	return stage == noNativeImport || stage == stagedForAnotherProject
}

func stageNativeImport(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, stage nativeImportStage) {
	t.Helper()
	if stage == noNativeImport {
		return
	}
	importGeneration, project := int64(generation), "LEGION"
	if stage == stagedAtAnEarlierGeneration {
		if generation == 0 {
			t.Fatalf("%s stands at generation 0, so no import row can name an earlier one", key)
		}
		importGeneration--
	}
	if stage == stagedForAnotherProject {
		project = "OTHER"
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
			values ($1, $3, gen_random_uuid(), $2, '[]', '{}')`, key, importGeneration, project); err != nil {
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

func TestAReportBesideALegacyJoinWaitCannotMoveAnImportOwnedIssue(t *testing.T) {
	t.Parallel()
	for _, tc := range nativeImportCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "d", steps: []string{"implementer"}, agents: []claim.Agent{"impl-d"}, state: record.TaskWaiting})
			key, generation := f.issue.Key, f.issue.Generation
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				ctx := t.Context()
				if err := f.engine.store.MoveTask(ctx, tx, storedTaskID(t, tx, f.engine.store, key, generation, "d"),
					stepPlace(1), record.TaskRunning); err != nil {
					return err
				}
				_, err := recordtest.SeedLegacyJoinWait(ctx, tx, key, generation, "d", stepClock)
				return err
			})
			stageNativeImport(t, f.pool, key, generation, tc.stage)
			before := tasksOf(t, f.pool, f.engine, key)
			assertTask(t, before, "a", record.TaskRunning, stepPlace(1))
			assertWaits(t, before, "d", stepPlace(1), record.StepWaitJoin)
			startsBefore := len(superviseRowsOf(t, f.pool, key, "start"))

			result := f.complete("a", claim.RoleImplementer, "impl-a", "", "a-implemented")

			after := tasksOf(t, f.pool, f.engine, key)
			assertWaits(t, after, "d", stepPlace(1), record.StepWaitJoin)
			newStarts := len(superviseRowsOf(t, f.pool, key, "start")) - startsBefore
			if tc.stage.positional() {
				if result.Refusal != nil || after["a"].Place.Kind != record.PlaceMerge || newStarts == 0 {
					t.Fatalf("positional control: task a is %s at %+v with %d new starts and refusal %+v, want a merge and its start",
						after["a"].State, after["a"].Place, newStarts, result.Refusal)
				}
				return
			}
			if after["a"].Place != stepPlace(1) || after["a"].State != record.TaskRunning || newStarts != 0 {
				t.Fatalf("report moved positional task a to %s at %+v and queued %d starts for %s, want no positional movement or starts",
					after["a"].State, after["a"].Place, newStarts, key)
			}
			if result.Refusal == nil {
				t.Fatal("the positional report was not refused")
			}
			if replay := f.complete("a", claim.RoleImplementer, "impl-a", "", "a-implemented"); !replay.Duplicate {
				t.Fatalf("the refused report was handled again on replay: %+v", replay)
			}
			if got := len(superviseRowsOf(t, f.pool, key, "start")); got != startsBefore {
				t.Fatalf("the positional report replay left %d starts, want %d", got, startsBefore)
			}
		})
	}
}

// Review 6566709761 of #17649: before #17464's ownership guard, a fact that wrote only the title of an issue the
// upgrade staged ended its legacy join wait and started the positional step. No settle ends a legacy join wait now,
// whether the native import owns the issue or not, so the fact writes the title and leaves the wait and the step as
// they were.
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
	return f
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

			if tc.stage.positional() {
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
			if tc.stage.positional() {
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
