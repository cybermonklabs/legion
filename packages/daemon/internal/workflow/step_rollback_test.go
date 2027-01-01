package workflow

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

func TestAStepTheEarlierReleaseStartedEndsInARecordOfItsOwn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		open bool
	}{
		{name: "its place's run had ended at the rollback"},
		{name: "its place's run was still open at the rollback", open: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, stepRoot(t, pool, phase.Implementing), phase.Implementing)
			move(t, pool, stepEngine(nil), "LEGION-208", TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
			if !tc.open {
				move(t, pool, stepEngine(nil), "LEGION-208", TriggerTesterFailed, record.TaskPlace{}, record.PhaseRow{})
			}
			before := len(stepWrites(t, pool, "LEGION-208"))
			rollBackFrom := databaseNow(t, pool)
			rollBackStepRecords(t, pool)
			rollBackTo := databaseNow(t, pool)
			secondRun := databaseNow(t, pool)
			execSQL(t, pool, `update issues set phase = 'testing' where key = 'LEGION-208'`)
			execSQL(t, pool, `update plan_tasks set running_kind = 'step', position = 3, state = 'running'
				where issue = 'LEGION-208' and generation = 1 and task = 'default'`)
			execSQL(t, pool, `update phases set entry = entry + 1, entry_raised_at = $1,
				claim = $2, step_task = 'default', step_place = 3 where issue = 'LEGION-208' and role = 'tester'`,
				secondRun, treeRoleToken(t, "LEGION-208", claim.RoleTester))
			rollForwardStepRecords(t, pool)
			counted := StepID("LEGION-208", 1, placeOf("step", 3), 1)
			abandoned, abandonedStep, abandonedRole := counted, 3, claim.RoleTester
			if !tc.open {
				abandoned, abandonedStep, abandonedRole = StepID("LEGION-208", 1, placeOf("step", 2), 2), 2, claim.RoleImplementer
			}
			ended := stepWrites(t, pool, "LEGION-208")[before:]
			if len(ended) != 1 {
				t.Fatalf("the roll forward wrote %+v, want the end of the run open at the rollback, which the earlier release ended", ended)
			}
			assertEnd(t, ended[0], "step", abandonedStep, 1, "stopped", nil)
			if at := ended[0].EndedAt; ended[0].ID != abandoned || at == nil || at.Before(rollBackFrom) || at.After(rollBackTo) ||
				ended[0].Agent != treeRoleToken(t, "LEGION-208", abandonedRole) || ended[0].StartedAt == nil || !ended[0].StartedAt.Equal(stepClock) {
				t.Fatalf("the roll forward's end = %+v, want the record %s, its %s and its start at %s, stopped at the rollback, between %s and %s",
					ended[0], abandoned, abandonedRole, stepClock, rollBackFrom, rollBackTo)
			}
			legacy := capturedStepRuns(t, pool, "LEGION-208")
			if !slices.ContainsFunc(legacy.Runs, func(run store.LegacyTaskRun) bool {
				return run.ID("LEGION-208") == abandoned && run.State != "open" &&
					run.Claim == treeRoleToken(t, "LEGION-208", abandonedRole) && run.StartedAt != nil && run.StartedAt.Equal(stepClock)
			}) {
				t.Fatalf("the import did not keep the abandoned run %s with its rollback end: %+v", abandoned, legacy.Runs)
			}
			var tasks []byte
			if err := pool.QueryRow(t.Context(), `select tasks from task_workflow_imports where issue = 'LEGION-208' and project = 'LEGION'`).
				Scan(&tasks); err != nil {
				t.Fatalf("read the import's tasks: %v", err)
			}
			live, err := legacy.WithUncountedRuns("LEGION-208", 1, tasks)
			if err != nil {
				t.Fatalf("open the earlier release's tester run in the import: %v", err)
			}
			want := StepID("LEGION-208", 1, placeOf("step", 3), 2)
			if !slices.ContainsFunc(live.Runs, func(run store.LegacyTaskRun) bool {
				return run.ID("LEGION-208") == want && run.State == "open" && run.Uncounted &&
					run.StartedAt != nil && run.StartedAt.Equal(secondRun) && run.Claim == treeRoleToken(t, "LEGION-208", claim.RoleTester)
			}) {
				gaps, err := legacy.UncountedRunGaps("LEGION-208", 1, tasks)
				t.Fatalf("the import opens %+v, want the second tester run %s at %s: gaps %+v (%v)", live.Runs, want, secondRun, gaps, err)
			}

			before = len(stepWrites(t, pool, "LEGION-208"))
			move(t, pool, stepEngine(nil), "LEGION-208", TriggerTesterPassed, record.TaskPlace{}, record.PhaseRow{})
			if after := stepWrites(t, pool, "LEGION-208")[before:]; len(after) != 0 {
				t.Fatalf("the positional completion wrote %+v, want the tester run %s left to Dispatch", after, want)
			}
		})
	}
}

func execSQL(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func databaseNow(t *testing.T, pool *pgxpool.Pool) time.Time {
	t.Helper()
	var now time.Time
	if err := pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	return now
}

const stepRunsMigration = 20261207052831

const legacyReviewerRunsMigration = 20261210084214

const signOffTimeMigration = 20261217084900

const noRoundCountMigration = 20261217084908

const generationBoundsMigration = 20261215102522

func rollBackStepRecords(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	for _, version := range []int{migrations.RetainedTaskHistory, migrations.TaskRetros, noRoundCountMigration, signOffTimeMigration, generationBoundsMigration, legacyReviewerRunsMigration, stepRunsMigration, migrations.StepRecordsRollForward} {
		block, err := migrations.WayBack(version)
		if err != nil {
			t.Fatalf("read the way back of migration %d: %v", version, err)
		}
		execSQL(t, pool, block)
	}
}

func rollForwardStepRecords(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	st, err := testpg.OpenStore(t.Context(), pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	if applied, err := st.Migrate(t.Context()); err != nil || applied != 8 {
		t.Fatalf("the roll forward's Migrate applied %d migrations, %v; want the eight the ways back re-armed", applied, err)
	}
	rebooted(t, pool)
}

func TestTaskRetroRecordsSurviveRollingBackStepRecords(t *testing.T) {
	t.Parallel()
	r, root, mark, _ := twoMergingRetros(t)
	r.at(2 * time.Minute)
	for _, tc := range []struct {
		task  string
		agent claim.Agent
	}{{"a", "implementer"}, {"b", "implementer-2"}} {
		mustTake(t, "report task "+tc.task+"'s retro", r.apply("retro-"+tc.task, intake.RetroReport{
			Issue: root.Key, Generation: root.Generation, Task: tc.task, Claim: agentClaim(t, root.Key, tc.agent),
		}))
	}
	if bounds := rowsSince(t, r.pool, root.Key, "retro_bound", mark); len(bounds) != 0 {
		t.Fatalf("before the rollback, queued retro bounds = %d; want none: no clock ends a retro", len(bounds))
	}

	rollBackStepRecords(t, r.pool)
	rollForwardStepRecords(t, r.pool)

	seedRecord(t, r.pool, func(tx pgx.Tx) error {
		retros, err := r.engine.store.RetrosOfRun(t.Context(), tx, root.Key, root.Generation)
		if err != nil {
			return err
		}
		if len(retros) != 2 {
			t.Fatalf("retro records after roll-forward = %+v; want both task-owned reports", retros)
		}
		for i, task := range []string{"a", "b"} {
			retro := retros[i]
			if retro.Task != task || retro.EndedAt == nil || !retro.EndedAt.Equal(r.engine.now()) ||
				retro.Outcome != record.RetroOutcomePassed || retro.EndedBy != record.RetroEndReport {
				t.Fatalf("retro of task %s after roll-forward = %+v; want its report still recorded", task, retro)
			}
		}
		return nil
	})
}
