package store

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// subOwnersVersion is the version of the migration this file tests, so a test can migrate through
// everything before it whatever lands beside it.
const subOwnersVersion = 20261207020714

// subOwnersRelease names the release whose way back the migration's header carries, as a failure
// to read that block names it.
const subOwnersRelease = "the release that holds a task at its parts"

// subOwnerClaimRow writes the idle claim $1 of role sub-owner on LEGION-208, as a sub-owner's
// claim of a task of that issue is (claim.RoleSubOwner, plan.SubOwnerAgent).
const subOwnerClaimRow = `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
	launch_failures, prompt_failures, prompt_retires, uncertain_streak)
	values ($1, 'legion', 'LEGION-208', 'LEGION-208', 'sub-owner', 1, '', '', 'idle', 0, 0, 0, 0)`

// refusedByCheck says whether err is the refusal of the check constraint named constraint (SQLSTATE
// 23514): a write the check refuses, not one that failed for another reason. A check added over a
// row it refuses names the constraint in its message, so the message counts too.
func refusedByCheck(err error, constraint string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23514" &&
		(pgErr.ConstraintName == constraint || strings.Contains(pgErr.Message, `"`+constraint+`"`))
}

// subOwnersRows is the writes the tests of the migration make on store, for the issue LEGION-208
// at generation 1, as the release before writes them: each statement names its columns.
type subOwnersRows struct {
	t     *testing.T
	store *Store
}

// exec runs sql on the store.
func (r subOwnersRows) exec(sql string, args ...any) error {
	_, err := r.store.Pool().Exec(context.Background(), sql, args...)
	return err
}

// plan records version 1 of the plan of LEGION-208 at generation 1, which each task row names.
func (r subOwnersRows) plan() {
	r.t.Helper()
	if err := r.exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ('LEGION-208', 1, 1, 'owner', 'artifact-208', 'legion-legion-legion-208-architect', now())`); err != nil {
		r.t.Fatalf("record the plan of LEGION-208: %v", err)
	}
}

// task writes task in state at the act of kind at position, stopped for reason where state is
// stopped or left.
func (r subOwnersRows) task(task, state, kind string, position int, reason string) error {
	return r.exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, owner_role, state, stopped_reason, running_kind, position)
		values ('LEGION-208', 1, $1, 1, 'Build the widget.', 'architect', $2, $3, $4, $5)`, task, state, reason, kind, position)
}

// standAt writes task, a task with a sub-owner, running at the act of kind at position.
func (r subOwnersRows) standAt(task, kind string, position int) error {
	return r.task(task, "running", kind, position, "")
}

// taskOf is task id of the plan of LEGION-208 at generation, as the record reads it (record's
// Plan). A plan that holds no such task stops the test.
func taskOf(t *testing.T, store *Store, generation uint64, id string) record.PlanTask {
	t.Helper()
	var stored *record.StoredPlan
	inTx(t, store, func(tx pgx.Tx) error {
		var err error
		stored, err = record.NewStore().Plan(context.Background(), tx, "LEGION-208", generation)
		return err
	})
	if stored != nil {
		for _, task := range stored.Tasks {
			if task.Task == id {
				return task
			}
		}
	}
	t.Fatalf("the plan of LEGION-208 at generation %d holds no task %s", generation, id)
	return record.PlanTask{}
}

// 20261207020714 lets a task stand at its parts and at its report (record.PlaceParts,
// record.PlaceReported), each at position 0, and keeps the parts whose join GitHub refused
// (record.PlanTask.PartsConflicts). Before it the store refuses a task at its parts, by the
// running kind's check (SQLSTATE 23514), named. After it such a task is taken, while a task at its
// parts at position 1 is still refused, by the place check, and so is an act of no kind. A task the
// upgrade finds holds no part whose join conflicted, and one that holds one reads back with that
// part alone. A carried plan keeps it with the task's place, and a plan started from its start
// holds none. The record moves a task to either act at position 0 (MoveTask) and refuses either at
// a position from 1. The control is the store before the migration: there the test fails on its
// second write, the task at its parts.
func TestTheStoreHoldsATaskAtItsParts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, subOwnersVersion-1)
	rows := subOwnersRows{t: t, store: store}
	rows.plan()
	if err := rows.standAt("f", record.PlaceParts, 0); !refusedByCheck(err, "plan_tasks_running_kind_check") {
		t.Fatalf("a task at its parts before the migration = %v, want the running kind's check to refuse it (23514)", err)
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the sub-owners: %v", err)
	}
	if err := rows.standAt("f", record.PlaceParts, 0); err != nil {
		t.Fatalf("a task at its parts after the migration: %v", err)
	}
	if err := rows.standAt("g", record.PlaceReported, 0); err != nil {
		t.Fatalf("a task at its report after the migration: %v", err)
	}
	if err := rows.standAt("h", record.PlaceParts, 1); !refusedByCheck(err, "plan_tasks_place_check") {
		t.Fatalf("a task at its parts at position 1 = %v, want the place check to refuse it (23514): only a step stands at a position from 1", err)
	}
	if err := rows.standAt("h", "review", 0); !refusedByCheck(err, "plan_tasks_running_kind_check") {
		t.Fatalf("a task at an act of no kind = %v, want the running kind's check to refuse it (23514)", err)
	}

	var found []string
	if err := store.Pool().QueryRow(ctx, `select parts_conflicts from plan_tasks
		where issue = 'LEGION-208' and generation = 1 and task = 'f'`).Scan(&found); err != nil {
		t.Fatalf("read the parts of f whose join conflicted: %v", err)
	}
	if found == nil || len(found) != 0 {
		t.Fatalf("the parts of f whose join conflicted = %#v, want '{}': no release before gave a task parts", found)
	}
	if err := rows.exec(`update plan_tasks set parts_conflicts = '{f2}' where issue = 'LEGION-208' and generation = 1 and task = 'f'`); err != nil {
		t.Fatalf("write the parts of f whose join conflicted: %v", err)
	}
	atParts, atReport := record.TaskPlace{Kind: record.PlaceParts}, record.TaskPlace{Kind: record.PlaceReported}
	if f := taskOf(t, store, 1, "f"); !slices.Equal(f.PartsConflicts, []string{"f2"}) || f.Place != atParts || !f.Place.Started() {
		t.Fatalf("task f holds the parts %v whose join conflicted, at %+v; want [f2], at its parts, started", f.PartsConflicts, f.Place)
	}
	if g := taskOf(t, store, 1, "g"); g.PartsConflicts != nil || g.Place != atReport {
		t.Fatalf("task g holds the parts %#v whose join conflicted, at %+v; want none, at its report", g.PartsConflicts, g.Place)
	}

	records := record.NewStore()
	inTx(t, store, func(tx pgx.Tx) error { return records.CarryPlan(ctx, tx, "LEGION-208", 1, 2, true) })
	if carried := taskOf(t, store, 2, "f"); !slices.Equal(carried.PartsConflicts, []string{"f2"}) || carried.Place != atParts {
		t.Fatalf("the carried task f holds the parts %v whose join conflicted, at %+v; want [f2], at its parts: a carried run goes on where it stood",
			carried.PartsConflicts, carried.Place)
	}
	inTx(t, store, func(tx pgx.Tx) error { return records.CarryPlan(ctx, tx, "LEGION-208", 1, 3, false) })
	if fresh := taskOf(t, store, 3, "f"); fresh.PartsConflicts != nil || fresh.State != record.TaskWaiting || fresh.Place.Started() {
		t.Fatalf("task f of the plan started from its start holds the parts %v whose join conflicted, %s at %+v; want none, waiting at no act",
			fresh.PartsConflicts, fresh.State, fresh.Place)
	}

	for _, place := range []record.TaskPlace{atParts, atReport} {
		inTx(t, store, func(tx pgx.Tx) error {
			return records.MoveTask(ctx, tx, "LEGION-208", 3, "f", place, record.TaskRunning)
		})
		if moved := taskOf(t, store, 3, "f"); moved.Place != place || moved.State != record.TaskRunning {
			t.Fatalf("task f moved to %+v stands %s at %+v, want running there", place, moved.State, moved.Place)
		}
	}
	for _, place := range []record.TaskPlace{{Kind: record.PlaceParts, Position: 1}, {Kind: record.PlaceReported, Position: 1}} {
		err := Transact(ctx, store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return records.MoveTask(ctx, tx, "LEGION-208", 3, "f", place, record.TaskRunning)
		})
		if err == nil || !strings.Contains(err.Error(), "no task stands at that place") {
			t.Fatalf("a move of task f to %+v = %v, want it refused: a task stands at its parts and its report at position 0 alone", place, err)
		}
	}
}

// subOwnersWayBackUpdate is the first and the last words of the way back's update of the tasks at
// parts or at reported, the statement the control takes off.
const (
	subOwnersWayBackUpdate    = "update plan_tasks set running_kind = ''"
	subOwnersWayBackUpdateEnd = "where running_kind in ('parts', 'reported');\n"
)

// The way back the header of 20261207020714 gives (migrations.WayBack) lets the release before read
// the store again. It stands each task at its parts or at its report at no act: a running one
// stopped for the reason the header names, and a stopped, done or left one in its state, with its
// reason; a task at a step keeps its place, and a waiting task at no act its own. Then the store
// refuses a task at its parts again, the column is gone, the claims check refuses a claim of role
// sub-owner again, and the version row is gone too, so the roll-forward runs the migration again,
// which takes such a task and such a claim. The control is the block without its update of the
// tasks: the check it writes again then refuses the tasks at their parts.
func TestMigrationSubOwnersWayBackStandsEachTaskAtItsPartsAtNoAct(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	block := wayBackOf(t, subOwnersVersion, subOwnersRelease)
	from, to := strings.Index(block, subOwnersWayBackUpdate), strings.Index(block, subOwnersWayBackUpdateEnd)
	if from < 0 || to < from {
		t.Fatalf("the way back of %d holds no update from %q to %q, the statement the control takes off", subOwnersVersion, subOwnersWayBackUpdate,
			subOwnersWayBackUpdateEnd)
	}
	withoutUpdate := block[:from] + block[to+len(subOwnersWayBackUpdateEnd):]
	for _, tc := range []struct {
		name  string
		block string
		ran   bool
	}{
		{name: "control: the block without its update fails on the running kind's check", block: withoutUpdate},
		{name: "the block", block: block, ran: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := emptyStore(t)
			if _, err := store.Migrate(ctx); err != nil {
				t.Fatalf("migrate: %v", err)
			}
			rows := subOwnersRows{t: t, store: store}
			rows.plan()
			for _, seed := range []struct {
				task, state, kind string
				position          int
				reason            string
			}{
				{"a", "running", record.PlaceStep, 1, ""},
				{"f", "running", record.PlaceParts, 0, ""},
				{"g", "running", record.PlaceReported, 0, ""},
				{"h", "done", record.PlaceReported, 0, ""},
				{"l", "left", record.PlaceParts, 0, "stopped by its owner"},
				{"s", "stopped", record.PlaceParts, 0, "stopped by its owner"},
				{"w", "waiting", "", 0, ""},
			} {
				if err := rows.task(seed.task, seed.state, seed.kind, seed.position, seed.reason); err != nil {
					t.Fatalf("seed task %s: %v", seed.task, err)
				}
			}
			if err := rows.exec(`update plan_tasks set parts_conflicts = '{f2}' where task = 'f'`); err != nil {
				t.Fatalf("seed the parts of f whose join conflicted: %v", err)
			}

			err := rows.exec(tc.block, pgx.QueryExecModeSimpleProtocol)
			if !tc.ran {
				if !refusedByCheck(err, "plan_tasks_running_kind_check") {
					t.Fatalf("the way back without its update = %v, want the running kind's check to refuse the tasks at their parts (23514)", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("run the way back: %v", err)
			}
			tasks := rowsAsText(t, store, `select concat_ws(' | ', task, state, running_kind, position, stopped_reason) from plan_tasks order by task`)
			want := []string{
				"a | running | step | 1 | ",
				"f | stopped |  | 0 | rolled back below sub-owners",
				"g | stopped |  | 0 | rolled back below sub-owners",
				"h | done |  | 0 | ",
				"l | left |  | 0 | stopped by its owner",
				"s | stopped |  | 0 | stopped by its owner",
				"w | waiting |  | 0 | ",
			}
			if !slices.Equal(tasks, want) {
				t.Fatalf("the tasks after the way back =\n%s\nwant\n%s", strings.Join(tasks, "\n"), strings.Join(want, "\n"))
			}
			if err := rows.standAt("p", record.PlaceParts, 0); !refusedByCheck(err, "plan_tasks_running_kind_check") {
				t.Fatalf("a task at its parts after the way back = %v, want the running kind's check to refuse it (23514)", err)
			}
			if err := rows.exec(`update plan_tasks set parts_conflicts = '{}'`); err == nil || !strings.Contains(err.Error(), "does not exist") {
				t.Fatalf("a write of plan_tasks.parts_conflicts after the way back = %v, want the column gone", err)
			}
			if err := rows.exec(subOwnerClaimRow, "legion-legion-legion-208-sub-owner-f"); !refusedByCheck(err, "claims_role_check") {
				t.Fatalf("a claim of role sub-owner after the way back = %v, want the claims check of 20261130141605 to refuse it (23514)", err)
			}
			if got := rowsAsText(t, store, `select count(*)::text from schema_version where version = 20261207020714`); got[0] != "0" {
				t.Fatalf("schema_version rows of %d after the way back = %s, want none", subOwnersVersion, got[0])
			}

			if _, err := store.Migrate(ctx); err != nil {
				t.Fatalf("roll forward after the way back: %v", err)
			}
			if err := rows.standAt("p", record.PlaceParts, 0); err != nil {
				t.Fatalf("a task at its parts after the roll-forward: %v", err)
			}
			if err := rows.exec(subOwnerClaimRow, "legion-legion-legion-208-sub-owner-f"); err != nil {
				t.Fatalf("a claim of role sub-owner after the roll-forward: %v", err)
			}
		})
	}
}

// The store of the release before, with a task at each place that release writes (no act, a step,
// the retro and the merge, in each state it writes there), migrates up: the running kind's check
// written again takes every row the table holds. The store then serves both releases: this
// release's record reads each task where it stood, holding no part whose join conflicted, and the
// release before's own insert, which names each column it writes and none of this migration's,
// lands with none. The way back then leaves the store as the release before left it: every task
// row, every check of plan_tasks and the role checks of claims, phases and issue_releases, the
// columns of plan_tasks as they were before the migration, and no version row of it, so the
// roll-forward applies it again. The negative control is the way back without its drop of the
// column, under which the columns are not as they were and this test fails.
func TestTheStoreOfTheReleaseBeforeTakesTheMigrationOfParts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, subOwnersVersion-1)
	rows := subOwnersRows{t: t, store: store}
	rows.plan()
	seeds := []struct {
		task, state, kind string
		position          int
		reason            string
	}{
		{"a", "waiting", "", 0, ""},
		{"b", "running", record.PlaceStep, 1, ""},
		{"c", "running", record.PlaceStep, 3, ""},
		{"d", "running", record.PlaceRetro, 0, ""},
		{"e", "running", record.PlaceMerge, 0, ""},
		{"f", "done", record.PlaceMerge, 0, ""},
		{"g", "stopped", record.PlaceStep, 2, "stopped by its owner"},
		{"h", "left", record.PlaceStep, 1, "stopped by its owner"},
		{"i", "stopped", "", 0, "stopped by its owner"},
	}
	for _, seed := range seeds {
		if err := rows.task(seed.task, seed.state, seed.kind, seed.position, seed.reason); err != nil {
			t.Fatalf("seed task %s as the release before writes it: %v", seed.task, err)
		}
	}
	const (
		tasks   = `select to_jsonb(t)::text from plan_tasks t order by issue, generation, task`
		checks  = `select conrelid::regclass::text || ' ' || conname || ' ' || pg_get_constraintdef(oid) from pg_constraint
			where conrelid in ('plan_tasks'::regclass, 'claims'::regclass, 'phases'::regclass, 'issue_releases'::regclass) and contype = 'c' order by 1`
		columns = `select column_name || ' ' || data_type || ' ' || coalesce(column_default, '') from information_schema.columns
			where table_schema = current_schema() and table_name = 'plan_tasks' order by ordinal_position`
		version = `select count(*)::text from schema_version where version = 20261207020714`
	)
	before := map[string][]string{"tasks": rowsAsText(t, store, tasks), "checks": rowsAsText(t, store, checks), "columns": rowsAsText(t, store, columns)}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate the store of the release before: %v", err)
	}
	for _, seed := range seeds {
		task := taskOf(t, store, 1, seed.task)
		if want := (record.TaskPlace{Kind: seed.kind, Position: seed.position}); task.Place != want || string(task.State) != seed.state ||
			task.StoppedReason != seed.reason || task.PartsConflicts != nil {
			t.Fatalf("task %s after the migration is %s at %+v (%q) with the parts %v whose join conflicted; want %s at %+v (%q) with none",
				seed.task, task.State, task.Place, task.StoppedReason, task.PartsConflicts, seed.state, want, seed.reason)
		}
	}
	if err := rows.task("j", "waiting", "", 0, ""); err != nil {
		t.Fatalf("the release before's insert after the migration: %v", err)
	}
	if j := taskOf(t, store, 1, "j"); j.PartsConflicts != nil {
		t.Fatalf("the task the release before inserted holds the parts %v whose join conflicted, want none", j.PartsConflicts)
	}
	if err := rows.exec(`delete from plan_tasks where task = 'j'`); err != nil {
		t.Fatalf("delete the release before's task: %v", err)
	}

	if err := rows.exec(wayBackOf(t, subOwnersVersion, subOwnersRelease), pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("run the way back: %v", err)
	}
	after := map[string][]string{"tasks": rowsAsText(t, store, tasks), "checks": rowsAsText(t, store, checks), "columns": rowsAsText(t, store, columns)}
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("the store after the way back =\n%q\nwant it as the release before left it =\n%q", after, before)
	}
	if got := rowsAsText(t, store, version); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("schema_version rows of %d after the way back = %v, want none", subOwnersVersion, got)
	}
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("roll forward after the way back: %v", err)
	}
	if got := rowsAsText(t, store, version); !slices.Equal(got, []string{"1"}) {
		t.Fatalf("schema_version rows of %d after the roll-forward = %v, want one", subOwnersVersion, got)
	}
}
