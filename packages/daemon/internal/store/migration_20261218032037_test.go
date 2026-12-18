package store

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

// taskRetrosVersion is the migration that moves each run's retro to the task whose retro it is
// (task_retros, INFRA-3570's R13).
const taskRetrosVersion = 20261218032037

// taskRetrosRelease names the release whose way back the migration's header carries, as a failure
// to read that block names it.
const taskRetrosRelease = "the release whose run holds one retro"

// The task retros migration gives each run whose retro started its retro on its task that merges
// (task_retros): LEGION-208's plan holds a, which b needs, so b merges and takes the retro open
// after its close; LEGION-209 has no plan rows, so its task default takes its retro that its report
// ended; LEGION-210's run never had a retro and gives none. run_retros keeps the run's start and its
// line and holds no retro column. Its way back, run twice, gives each run the retro of its task
// back, drops task_retros and the migration's version row, and the roll-forward moves them again.
//
// The faults it catches: a migration that gives a run's retro to a task that does not merge (a),
// or none to a run with no plan rows, and a way back that loses the retro of a run.
func TestTheTaskRetrosMigrationGivesEachRunsRetroToItsMergingTask(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	ctx := context.Background()
	migrateThrough(t, st, taskRetrosVersion-1)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`insert into run_retros (issue, generation, tree, started_at, retro_started_at, opened_at, bound_at, agent) values
		('LEGION-208', 1, 'LEGION-200', '2026-12-17T08:00:00Z', '2026-12-17T09:00:00Z', '2026-12-17T10:00:00Z', '2026-12-18T09:00:00Z',
			'legion-legion-legion-208-implementer')`)
	exec(`insert into run_retros (issue, generation, tree, started_at, retro_started_at, opened_at, bound_at, agent, ended_at, outcome, ended_by) values
		('LEGION-209', 1, 'LEGION-209', '2026-12-17T08:00:00Z', '2026-12-17T09:00:00Z', '2026-12-17T10:00:00Z', '2026-12-18T09:00:00Z',
			'legion-legion-legion-209-implementer', '2026-12-17T11:00:00Z', 'passed', 'report')`)
	exec(`insert into run_retros (issue, generation, tree, started_at) values ('LEGION-210', 1, 'LEGION-210', '2026-12-17T08:00:00Z')`)
	exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ('LEGION-208', 1, 1, 'owner', 'plan', 'owner', now())`)
	exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position, needs)
		values ('LEGION-208', 1, 'a', 1, 'A', 'done', 'step', 1, '{}'), ('LEGION-208', 1, 'b', 1, 'B', 'done', 'step', 1, '{a}')`)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	const retros = `select issue || ' ' || task || ' ' || tree || ' ' || (opened_at is not null)::text || ' ' || coalesce(ended_by, '')
		from task_retros order by issue, task`
	want := []string{"LEGION-208 b LEGION-200 true ", "LEGION-209 default LEGION-209 true report"}
	if got := rowsAsText(t, st, retros); !slices.Equal(got, want) {
		t.Fatalf("task_retros after the migration = %v, want %v", got, want)
	}
	if got := rowsAsText(t, st, `select count(*)::text from information_schema.columns where table_name = 'run_retros'
		and column_name in ('retro_started_at', 'opened_at', 'bound_at', 'agent', 'entry', 'ended_at', 'outcome', 'ended_by')`); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("run_retros holds %v retro columns after the migration, want none", got)
	}
	back := wayBackOf(t, taskRetrosVersion, taskRetrosRelease)
	for range 2 {
		if _, err := st.Pool().Exec(ctx, back, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("run the way back of the task retros: %v", err)
		}
	}
	if got, want := rowsAsText(t, st, `select issue || ' ' || coalesce(agent, '') || ' ' || coalesce(ended_by, '') || ' ' || (retro_started_at is not null)::text
		from run_retros order by issue`), []string{"LEGION-208 legion-legion-legion-208-implementer  true",
		"LEGION-209 legion-legion-legion-209-implementer report true", "LEGION-210   false"}; !slices.Equal(got, want) {
		t.Fatalf("run_retros after the way back = %v, want %v", got, want)
	}
	if got := rowsAsText(t, st, `select coalesce(to_regclass('task_retros')::text, 'none')`); !slices.Equal(got, []string{"none"}) {
		t.Fatalf("task_retros after the way back = %v, want none", got)
	}
	if timesRecorded(t, st, taskRetrosVersion) != 0 {
		t.Fatal("the way back kept the migration's version row")
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if got := rowsAsText(t, st, retros); !slices.Equal(got, want) {
		t.Fatalf("task_retros after the roll-forward = %v, want %v", got, want)
	}
}
