package store

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const generationBoundsVersion = 20261215102522

const generationBoundsRelease = "the release that bounds the generation of a run and of a plan"

func migrateGenerationBounds(t *testing.T, store *Store) (int, error) {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	through := slices.IndexFunc(all, func(migration migrations.Migration) bool { return migration.Version > generationBoundsVersion })
	if through < 0 {
		through = len(all)
	}
	return store.migrate(context.Background(), all[:through])
}

func TestARunIsOfAGenerationFromOneAndAPlanFromZero(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	exec := func(sql string) error { _, err := store.Pool().Exec(ctx, sql); return err }

	t.Run("a run", func(t *testing.T) {
		const run = `insert into step_starts (issue, generation, task, kind, attempt.place, attempt.starts, claim, run, entry, branch, role)
			values ('LEGION-1', %d, 'a', 'step', 1, %d, 'legion-legion-legion-1-implementer', 'open', 0, 'legion/LEGION-1', 'implementer')`
		if err := exec(fmt.Sprintf(run, 0, 1)); !refusedBy(err, "23514", "step_starts_generation_check") {
			t.Fatalf("a run at generation 0 = %v, want step_starts_generation_check to refuse it (23514)", err)
		}
		if err := exec(fmt.Sprintf(run, 1, 2)); err != nil {
			t.Fatalf("control: a run at generation 1 = %v, want it taken", err)
		}
	})

	plan := func(generation int) []string {
		return []string{
			fmt.Sprintf(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
				values ('LEGION-2', %d, 1, 'owner', 'doc', 'legion-legion-legion-2-architect', now())`, generation),
			fmt.Sprintf(`insert into plan_tasks (issue, generation, task, plan_version, block_text, state)
				values ('LEGION-2', %d, 'a', 1, 'Build it.', 'waiting')`, generation),
			fmt.Sprintf(`insert into retained_task_roles (issue, generation, task, member, role, type)
				values ('LEGION-2', %d, 'a', row(1, false), 'implementer', 'implementation')`, generation),
		}
	}
	for _, generation := range []int{0, 1} {
		for _, statement := range plan(generation) {
			if err := exec(statement); err != nil {
				t.Fatalf("control: a plan row at generation %d = %v, want it taken: %s", generation, err, statement)
			}
		}
	}
	for i, check := range []string{"issue_plans_generation_check", "plan_tasks_generation_check", "plan_steps_generation_check"} {
		t.Run(check, func(t *testing.T) {
			if err := exec(plan(-1)[i]); !refusedBy(err, "23514", check) {
				t.Fatalf("a plan row at generation -1 = %v, want %s to refuse it (23514)", err, check)
			}
		})
	}
}

func TestTheGenerationBoundsWayBackRestoresTheReleaseBeforeAndRunsTwice(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	shape := schemaShape(t, store)
	exec := func(sql string) error { _, err := store.Pool().Exec(ctx, sql); return err }
	const run = `insert into step_starts (issue, generation, task, kind, place, starts, claim, run, entry, branch, role)
		values ('LEGION-1', 0, 'a', 'step', 1, %d, 'legion-legion-legion-1-implementer', 'open', 0, 'legion/LEGION-1', 'implementer')`
	const checks = `select conrelid::regclass::text || ' ' || pg_get_constraintdef(oid) from pg_constraint
		where connamespace = current_schema()::regnamespace
		and conname in ('step_starts_generation_check', 'issue_plans_generation_check', 'plan_tasks_generation_check', 'plan_steps_generation_check')
		order by conname`

	restorePositionalStorage(t, store)
	for pass := 1; pass <= 2; pass++ {
		execAll(t, store, wayBackOf(t, generationBoundsVersion, generationBoundsRelease))
		if got, want := rowsAsText(t, store, checks), []string{"step_starts CHECK ((generation >= 0))"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the generation checks after way back run %d = %q, want the release before's %q alone", pass, got, want)
		}
		if got := timesRecorded(t, store, generationBoundsVersion); got != 0 {
			t.Fatalf("the version rows of the migration after way back run %d = %d, want none", pass, got)
		}
	}
	if err := exec(fmt.Sprintf(run, 1)); err != nil {
		t.Fatalf("the release before's run at generation 0 after the way back = %v, want it taken", err)
	}
	for _, row := range []string{
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ('LEGION-2', -1, 1, 'owner', 'doc', 'legion-legion-legion-2-architect', now())`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, state)
			values ('LEGION-2', -1, 'a', 1, 'Build it.', 'waiting')`,
		`insert into plan_steps (issue, generation, task, position, role, type)
			values ('LEGION-2', -1, 'a', 1, 'implementer', 'implementation')`,
	} {
		if err := exec(row); err != nil {
			t.Fatalf("a plan row at generation -1 after the way back = %v, want it taken: the release before checks no plan's generation: %s", err, row)
		}
	}

	if _, err := store.Migrate(ctx); err == nil || !strings.Contains(err.Error(), "issue_plans_generation_check") {
		t.Fatalf("the roll forward over a plan row of generation -1 = %v, want it stopped, naming issue_plans_generation_check", err)
	}
	execAll(t, store, `delete from issue_plans where issue = 'LEGION-2'`)

	if applied, err := store.Migrate(ctx); err != nil || applied != 3 {
		t.Fatalf("the roll forward applied %d migrations, %v; want the generation bounds, retained task history and the named view columns, over the rows the release before wrote", applied, err)
	}
	if got := schemaShape(t, store); !reflect.DeepEqual(got, shape) {
		extra, missing := shapeDiff(got, shape)
		t.Fatalf("the schema after the roll forward differs: extra %q; missing %q", extra, missing)
	}
	const validated = `select conname || ' ' || convalidated::text from pg_constraint
		where connamespace = current_schema()::regnamespace
		and conname in ('step_starts_generation_check', 'issue_plans_generation_check', 'plan_tasks_generation_check', 'plan_steps_generation_check')
		order by conname`
	if got, want := rowsAsText(t, store, validated), []string{"issue_plans_generation_check true", "plan_steps_generation_check true",
		"plan_tasks_generation_check true", "step_starts_generation_check true"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the generation checks after the roll forward = %q, want all four validated: %q", got, want)
	}
	const moved = `select concat_ws(' ', issue, generation, task, place, starts, run) from retained_runs where issue = 'LEGION-1' order by starts`
	if got, want := rowsAsText(t, store, moved), []string{"LEGION-1 1 a 1 1 ended"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the release before's run after the roll forward = %q, want it moved to generation 1 and ended, %q: the record holds no issue of it", got, want)
	}
	const after = `insert into step_starts (issue, generation, task, kind, attempt.place, attempt.starts, claim, run, entry, branch, role)
		values ('LEGION-1', 0, 'a', 'step', 1, 2, 'legion-legion-legion-1-implementer', 'open', 0, 'legion/LEGION-1', 'implementer')`
	if err := exec(after); !refusedBy(err, "23514", "step_starts_generation_check") {
		t.Fatalf("a run at generation 0 after the roll forward = %v, want step_starts_generation_check to refuse it (23514)", err)
	}
}

func TestTheGenerationBoundsUpgradeMovesEachRunOffGenerationZero(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, generationBoundsVersion-1)
	execAll(t, store,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('LEGION-301', 'LEGION-301', 'LEGION', 'admitted again', 'implementing', 2, 'in_progress', 'A', 1),
			('LEGION-302', 'LEGION-302', 'LEGION', 'at its first run', 'implementing', 1, 'in_progress', 'B', 1)`,
		`insert into step_starts (issue, generation, task, kind, place, starts, claim, run, entry, branch, role) values
			('LEGION-301', 0, 'a', 'step', 1, 1, 'legion-legion-legion-301-implementer', 'open', 0, 'legion/LEGION-301', 'implementer'),
			('LEGION-301', 0, 'b', 'step', 1, 1, 'legion-legion-legion-301-implementer', 'ended', 0, 'legion/LEGION-301', 'implementer'),
			('LEGION-301', 1, 'b', 'step', 1, 1, 'legion-legion-legion-301-implementer', 'ended', 2, 'legion/LEGION-301', 'implementer'),
			('LEGION-302', 0, 'a', 'step', 1, 1, 'legion-legion-legion-302-implementer', 'open', 0, 'legion/LEGION-302', 'implementer'),
			('LEGION-303', 0, 'a', 'step', 1, 1, 'legion-legion-legion-303-implementer', 'open', 0, 'legion/LEGION-303', 'implementer')`,
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ('LEGION-304', 0, 1, 'owner', 'doc', 'legion-legion-legion-304-architect', now())`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, state)
			values ('LEGION-304', 0, 'a', 1, 'Build it.', 'waiting')`,
		`insert into plan_steps (issue, generation, task, position, role, type)
			values ('LEGION-304', 0, 'a', 1, 'implementer', 'implementation')`)

	if applied, err := migrateGenerationBounds(t, store); err != nil || applied != 1 {
		t.Fatalf("the upgrade applied %d migrations, %v; want the generation bounds over these rows", applied, err)
	}
	const runs = `select concat_ws(' ', issue, generation, task, place, starts, run, entry) from step_starts order by issue, task, generation`
	want := []string{
		"LEGION-301 1 a 1 1 open 0",
		"LEGION-301 1 b 1 1 ended 2",
		"LEGION-302 1 a 1 1 ended 0",
		"LEGION-303 1 a 1 1 ended 0",
	}
	if got := rowsAsText(t, store, runs); !reflect.DeepEqual(got, want) {
		t.Fatalf("the runs after the upgrade = %q, want %q: each moved to generation 1, the open run of an issue standing above it alone still open, "+
			"and the row the move would write over gone", got, want)
	}
	const plan = `select concat_ws(' ', issue, generation, version) from issue_plans order by issue`
	if got, want := rowsAsText(t, store, plan), []string{"LEGION-304 0 1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the plan after the upgrade = %q, want %q: a plan given before its issue is recorded waits at generation 0", got, want)
	}
	const validated = `select conname || ' ' || convalidated::text from pg_constraint where connamespace = current_schema()::regnamespace
		and conname in ('step_starts_generation_check', 'issue_plans_generation_check', 'plan_tasks_generation_check', 'plan_steps_generation_check')
		order by conname`
	if got, want := rowsAsText(t, store, validated), []string{"issue_plans_generation_check true", "plan_steps_generation_check true",
		"plan_tasks_generation_check true", "step_starts_generation_check true"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the generation checks after the upgrade = %q, want all four validated: %q", got, want)
	}
}
