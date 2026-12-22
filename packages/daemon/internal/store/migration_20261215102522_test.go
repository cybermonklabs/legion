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

// generationBoundsVersion is the version of the migration this file tests, which replaces the
// generation check 20261207052831_step_runs writes on step_starts, so every database applies it
// after that one.
const generationBoundsVersion = 20261215102522

// generationBoundsRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const generationBoundsRelease = "the release that bounds the generation of a run and of a plan"

// migrateGenerationBounds is Migrate over the embedded migrations through this one alone
// (pg.Pool.Migrate), the set the release that ships it deploys, and answers how many it applied. A
// migration a later release adds is never applied here, so the upgrade's count is of this
// migration alone, whatever lands above it.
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

// 20261215102522 bounds the generation of a run and of a plan. A run belongs to a generation the
// issue was admitted at, which is 1 or more, so step_starts refuses generation 0
// (step_starts_generation_check). A plan an owner gives before the daemon records its issue is
// written at generation 0 and waits there for the issue's first step, so issue_plans, plan_tasks
// and plan_steps take 0 and refuse only a negative generation (their *_generation_check). Each
// refusal is the named check's (SQLSTATE 23514). The controls: a run at generation 1 is taken, and a
// plan at generation 0 (the plan given before its issue is recorded) and at generation 1 are taken,
// which holds each refusal to the generation and not to another column. For plan_tasks and
// plan_steps, which reference a parent at their own generation, the row's own check is evaluated
// before the foreign key's after-trigger, so a negative insert is refused by the generation check
// and not by the missing parent.
func TestARunIsOfAGenerationFromOneAndAPlanFromZero(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	exec := func(sql string) error { _, err := store.Pool().Exec(ctx, sql); return err }

	t.Run("a run", func(t *testing.T) {
		const run = `insert into step_starts (issue, generation, task, kind, place, starts, claim, run, entry, branch, role)
			values ('LEGION-1', %d, 'a', 'step', 1, %d, 'legion-legion-legion-1-implementer', 'open', 0, 'legion/LEGION-1', 'implementer')`
		if err := exec(fmt.Sprintf(run, 0, 1)); !refusedBy(err, "23514", "step_starts_generation_check") {
			t.Fatalf("a run at generation 0 = %v, want step_starts_generation_check to refuse it (23514)", err)
		}
		if err := exec(fmt.Sprintf(run, 1, 2)); err != nil {
			t.Fatalf("control: a run at generation 1 = %v, want it taken", err)
		}
	})

	// A plan at each generation, its version, a task and a step, as register_plan writes it.
	plan := func(generation int) []string {
		return []string{
			fmt.Sprintf(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
				values ('LEGION-2', %d, 1, 'owner', 'doc', 'legion-legion-legion-2-architect', now())`, generation),
			fmt.Sprintf(`insert into plan_tasks (issue, generation, task, plan_version, block_text, state)
				values ('LEGION-2', %d, 'a', 1, 'Build it.', 'waiting')`, generation),
			fmt.Sprintf(`insert into plan_steps (issue, generation, task, position, role, type)
				values ('LEGION-2', %d, 'a', 1, 'implementer', 'implementation')`, generation),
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

// The way back of 20261215102522, the last paragraph of its header (migrations.WayBack), leaves the
// store the release before runs: step_starts holds that release's check (generation >= 0) again,
// so it takes a run of generation 0, and the plan tables hold no generation check, so they take a
// negative generation. Run twice, as a second rollback before any roll forward runs it, it runs
// with no error and changes nothing.
//
// The roll forward then reads the rows the release before wrote. A plan row of a negative
// generation, which no release writes, stops it, naming the check: a validated check refuses such
// a row loudly rather than leaving it where no writer can touch it. With that row gone the roll
// forward moves the run of generation 0 to generation 1 and ends it, since the record holds no
// issue of it, leaves the schema the migration first made, holds each of the four checks
// validated (pg_constraint.convalidated true), and refuses a new run of generation 0.
//
// The faults it catches are a header whose way back is not its last paragraph, which runs the
// header's prose as SQL; a way back that drops a check its first run already dropped (no `if
// exists`), which aborts the second run; one that leaves this release's checks standing, under
// which the release before's run of generation 0 is refused; and a roll forward that adds a check
// NOT VALID, which leaves the release before's run at generation 0 and its check unvalidated.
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

	if applied, err := store.Migrate(ctx); err != nil || applied != 1 {
		t.Fatalf("the roll forward applied %d migrations, %v; want this one, over the rows the release before wrote", applied, err)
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
	const moved = `select concat_ws(' ', issue, generation, task, place, starts, run) from step_starts where issue = 'LEGION-1' order by starts`
	if got, want := rowsAsText(t, store, moved), []string{"LEGION-1 1 a 1 1 ended"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the release before's run after the roll forward = %q, want it moved to generation 1 and ended, %q: the record holds no issue of it", got, want)
	}
	if err := exec(fmt.Sprintf(run, 2)); !refusedBy(err, "23514", "step_starts_generation_check") {
		t.Fatalf("a run at generation 0 after the roll forward = %v, want step_starts_generation_check to refuse it (23514)", err)
	}
}

// The upgrade moves each run of generation 0 a database this release upgrades can hold, as
// 20261207052831's own upgrade backfills one, off that generation before it checks the column: to
// generation 1, the first an admission mints. A run of an issue standing above generation 1 stays
// as it stands, open or ended, so the daemon's settle ends an open one as the run of another
// generation it always was; a run whose issue the record holds at generation 1 or no longer holds
// at all is ended here, since no agent holds it and generation 1 is the issue's own. A row the
// move would write over, the same place and count of starts already standing at generation 1, is
// deleted: the row at generation 1 is the one the record reads. A plan at generation 0 is left
// where it stands, which its check takes.
//
// Then each of the four checks reads validated, by name, over every row.
//
// The faults it catches are a move that leaves a run of generation 0 standing, under which the
// validate fails the upgrade; one that writes over the row standing at generation 1, under which
// the move fails on the primary key; one that leaves an open run at its issue's own generation, or
// of no issue, with no agent; and a check left unvalidated or missing.
func TestTheGenerationBoundsUpgradeMovesEachRunOffGenerationZero(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, generationBoundsVersion-1)
	execAll(t, store,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('LEGION-301', 'LEGION-301', 'LEGION', 'admitted again', 'implementing', 2, 'in_progress', 'A', 1),
			('LEGION-302', 'LEGION-302', 'LEGION', 'at its first run', 'implementing', 1, 'in_progress', 'B', 1)`,
		// The re-admitted issue's open run of generation 0, its ended run of a place that already
		// holds a row at generation 1, the open run of the issue standing at generation 1, and the
		// open run of an issue the record holds no row of.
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
