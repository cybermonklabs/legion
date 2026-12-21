package store

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// 20261221050433 gives each phases row that holds a completion, a handoff commit or a handoff
// record, at the zero time a completion time: an implementer's row at a step place its entry's
// raise, else its issue's moved_at, below the earliest real completion of its own task; every other
// row 1970-01-01T00:00:00.001Z. It sets no other row, and it records each row it set, with the
// time it gave, in phase_completed_at_backfill.
//
// The store is built from before 0026, which added completed_at, so the implementer's row seeded
// there is one 0026 gave the zero time; the migrations between key it at the implementer's step,
// place 2 of the default steps, and it has no raise, so it takes the issue's moved_at. The rows
// seeded at the release before this migration are each of the other kinds: the implementer's row
// at the retro (place 0) and a planner's row of no step, each holding a completion at the zero
// time; a reviewer's record at the zero time with a raised entry; a tester's commit with a real
// completion time; and a merger's row with no completion. A second run of the migration's
// statements changes nothing. Its way back, the last paragraph of its header
// (migrations.WayBack), puts the zero time back on each row the migration set and still holds the
// time it gave, of all three kinds, and on no other row: a row completed again since keeps its own
// time. The roll-forward sets the rows again.
func TestTheBackfillCompletesEachRowThatHoldsACompletionAndItsWayBackRestoresExactlyThem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	migrateThrough(t, st, 25)
	exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-208', 'LEGION-208', 'LEGION', 'root', 'implementing', 1, 'in_progress', 'A', 1)`)
	exec(`insert into phases (issue, role, claim, handoff_commit, rounds, verdict)
		values ('LEGION-208', 'implementer', 'legion-LEGION-208-implementer', 'c-old', 0, '')`)

	migrateThrough(t, st, migrations.PhaseCompletedAtBackfill-1)
	moved := time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC)
	raised := time.Date(2026, 12, 2, 9, 30, 0, 0, time.UTC)
	tested := time.Date(2026, 12, 5, 14, 0, 0, 0, time.UTC)
	exec(`update issues set moved_at = $1 where key = 'LEGION-208'`, moved)
	exec(`insert into phases (issue, role, claim, handoff_commit, handoff_record, verdict, step_task, step_place, entry_raised_at)
		values ('LEGION-208', 'implementer', 'legion-LEGION-208-implementer', '', 'rec-retro', '', 'default', 0, $1)`, raised)
	exec(`insert into phases (issue, role, claim, handoff_commit, verdict, step_task, step_place, entry_raised_at)
		values ('LEGION-208', 'planner', 'legion-LEGION-208-planner', 'c-plan', '', '', 0, $1)`, raised)
	exec(`insert into phases (issue, role, claim, handoff_commit, handoff_record, verdict, step_task, step_place, entry_raised_at)
		values ('LEGION-208', 'reviewer', 'legion-LEGION-208-reviewer', '', 'rec-1', '', 'default', 4, $1)`, raised)
	exec(`insert into phases (issue, role, claim, handoff_commit, verdict, step_task, step_place, completed_at)
		values ('LEGION-208', 'tester', 'legion-LEGION-208-tester', 'c-tested', '', 'default', 3, $1)`, tested)
	exec(`insert into phases (issue, role, claim, handoff_commit, verdict, step_task, step_place)
		values ('LEGION-208', 'merger', 'legion-LEGION-208-merger', '', '', 'default', 5)`)
	const rows = `select role || '/' || step_task || '/' || step_place || '/' || handoff_commit || '/' || handoff_record || '/' ||
		to_char(completed_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS') from phases where issue = 'LEGION-208' order by role, step_task, step_place`
	before := []string{
		"implementer/default/0//rec-retro/0001-01-01T00:00:00.000",
		"implementer/default/2/c-old//0001-01-01T00:00:00.000",
		"merger/default/5///0001-01-01T00:00:00.000",
		"planner//0/c-plan//0001-01-01T00:00:00.000",
		"reviewer/default/4//rec-1/0001-01-01T00:00:00.000",
		"tester/default/3/c-tested//2026-12-05T14:00:00.000",
	}
	if got := rowsAsText(t, st, rows); !reflect.DeepEqual(got, before) {
		t.Fatalf("before the migration the rows are %v, want %v: the row seeded before 0026 at the zero time beside the five others", got, before)
	}

	migrateThrough(t, st, migrations.PhaseCompletedAtBackfill)
	after := []string{
		"implementer/default/0//rec-retro/1970-01-01T00:00:00.001",
		"implementer/default/2/c-old//2026-11-03T10:00:00.000",
		"merger/default/5///0001-01-01T00:00:00.000",
		"planner//0/c-plan//1970-01-01T00:00:00.001",
		"reviewer/default/4//rec-1/1970-01-01T00:00:00.001",
		"tester/default/3/c-tested//2026-12-05T14:00:00.000",
	}
	if got := rowsAsText(t, st, rows); !reflect.DeepEqual(got, after) {
		t.Fatalf("after the migration the rows are %v, want %v: the implementer's step row at the issue's moved_at, every other completion at 1970-01-01T00:00:00.001, the others as they were", got, after)
	}
	const recorded = `select role || '/' || step_task || '/' || step_place || '/' || to_char(completed_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS')
		from phase_completed_at_backfill order by role, step_task, step_place`
	set := []string{
		"implementer/default/0/1970-01-01T00:00:00.001",
		"implementer/default/2/2026-11-03T10:00:00.000",
		"planner//0/1970-01-01T00:00:00.001",
		"reviewer/default/4/1970-01-01T00:00:00.001",
	}
	if got := rowsAsText(t, st, recorded); !reflect.DeepEqual(got, set) {
		t.Fatalf("the rows the migration recorded are %v, want %v", got, set)
	}

	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(all, func(m migrations.Migration) bool { return m.Version == migrations.PhaseCompletedAtBackfill })
	if at < 0 {
		t.Fatalf("no embedded migration has the version %d", migrations.PhaseCompletedAtBackfill)
	}
	exec(all[at].SQL)
	if got := rowsAsText(t, st, rows); !reflect.DeepEqual(got, after) {
		t.Fatalf("a second run of the migration left the rows %v, want %v unchanged", got, after)
	}
	if got := rowsAsText(t, st, recorded); !reflect.DeepEqual(got, set) {
		t.Fatalf("a second run of the migration left the recorded rows %v, want %v unchanged", got, set)
	}

	// The reviewer completes again after the migration: its row holds the time of that completion.
	again := time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)
	exec(`update phases set completed_at = $1, handoff_record = 'rec-2' where issue = 'LEGION-208' and role = 'reviewer'`, again)
	exec(wayBackOf(t, migrations.PhaseCompletedAtBackfill, "the release before the backfill of completion times"))
	back := []string{
		"implementer/default/0//rec-retro/0001-01-01T00:00:00.000",
		"implementer/default/2/c-old//0001-01-01T00:00:00.000",
		"merger/default/5///0001-01-01T00:00:00.000",
		"planner//0/c-plan//0001-01-01T00:00:00.000",
		"reviewer/default/4//rec-2/2026-12-21T08:00:00.000",
		"tester/default/3/c-tested//2026-12-05T14:00:00.000",
	}
	if got := rowsAsText(t, st, rows); !reflect.DeepEqual(got, back) {
		t.Fatalf("after the way back the rows are %v, want %v: only the rows the migration set and that kept their time back at the zero time", got, back)
	}
	if got := rowsAsText(t, st, `select count(*)::text from information_schema.tables where table_name = 'phase_completed_at_backfill'`); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("after the way back the side table count = %v, want none", got)
	}
	if got := rowsAsText(t, st, `select count(*)::text from schema_version where version = $1`, migrations.PhaseCompletedAtBackfill); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("after the way back the migration's version rows = %v, want none", got)
	}

	migrateThrough(t, st, migrations.PhaseCompletedAtBackfill)
	forward := []string{
		"implementer/default/0//rec-retro/1970-01-01T00:00:00.001",
		"implementer/default/2/c-old//2026-11-03T10:00:00.000",
		"merger/default/5///0001-01-01T00:00:00.000",
		"planner//0/c-plan//1970-01-01T00:00:00.001",
		"reviewer/default/4//rec-2/2026-12-21T08:00:00.000",
		"tester/default/3/c-tested//2026-12-05T14:00:00.000",
	}
	if got := rowsAsText(t, st, rows); !reflect.DeepEqual(got, forward) {
		t.Fatalf("after the roll-forward the rows are %v, want %v", got, forward)
	}
}

// An implementer's row at a step place takes its raise rounded up to the millisecond, but at most
// one millisecond before the earliest real completion of its own task, which the report a move
// carries compares it with (workflowcore's lastReport, which reads the task's rows alone). The
// implementer's row of task a, raised after the tester's real completion on a, takes one
// millisecond before it. The implementer's row of task b, raised after the implementer's real
// completion on task c and after the implementer's real completion on its row of no step, keeps its
// raise: no reader orders b's row against another task's or a row of no step, and a bound there
// would put the row below its run's start, which the read of the handoff compares it with. The
// implementer's row of task d keeps its raise, rounded up to the millisecond. Rounding up meets the
// bound on task g, whose raise .998500 rounds to .999, the bound, and passes it on task h, whose
// raise .999500 rounds to the tester's own completion: each takes the bound. A reviewer's row with a
// later raise, the implementer's row at the retro of task f and a planner's row of no step take
// 1970-01-01T00:00:00.001Z.
func TestTheBackfillSortsBeforeEveryRealCompletionOfItsOwnTask(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, migrations.PhaseCompletedAtBackfill-1)
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-208', 'LEGION-208', 'LEGION', 'root', 'implementing', 1, 'in_progress', 'A', 1)`)
	row := func(role, task string, place int, raised, completed string) {
		t.Helper()
		commit := "c-" + role + "-" + task
		if completed == "" {
			exec(`insert into phases (issue, role, claim, handoff_commit, verdict, step_task, step_place, entry_raised_at)
				values ('LEGION-208', $1::text, 'legion-LEGION-208-' || $1::text, $2, '', $3, $4, $5::text::timestamptz)`, role, commit, task, place, raised)
			return
		}
		exec(`insert into phases (issue, role, claim, handoff_commit, verdict, step_task, step_place, completed_at)
			values ('LEGION-208', $1::text, 'legion-LEGION-208-' || $1::text, $2, '', $3, $4, $5::text::timestamptz)`, role, commit, task, place, completed)
	}
	row("implementer", "a", 2, "2026-12-03 10:00:00+00", "")
	row("tester", "a", 3, "", "2026-12-02 08:00:00+00")
	row("implementer", "b", 1, "2026-12-04 10:00:00+00", "")
	row("implementer", "c", 1, "", "2026-12-02 09:00:00+00")
	row("implementer", "d", 1, "2026-12-02 06:00:00.123456+00", "")
	row("merger", "e", 7, "", "2026-11-30 06:00:00+00")
	row("implementer", "f", 0, "2026-12-06 10:00:00+00", "")
	row("reviewer", "f", 4, "2026-12-06 10:00:00+00", "")
	row("planner", "", 0, "2026-12-06 10:00:00+00", "")
	row("implementer", "", 0, "", "2026-12-03 10:00:00+00")
	row("implementer", "g", 1, "2026-12-01 05:59:59.9985+00", "")
	row("tester", "g", 2, "", "2026-12-01 06:00:00+00")
	row("implementer", "h", 1, "2026-12-01 04:59:59.9995+00", "")
	row("tester", "h", 2, "", "2026-12-01 05:00:00+00")

	migrateThrough(t, st, migrations.PhaseCompletedAtBackfill)
	got := rowsAsText(t, st, `select role || '/' || step_task || '/' || step_place || '/' || to_char(completed_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US')
		from phases where issue = 'LEGION-208' order by step_task, role`)
	want := []string{
		"implementer//0/2026-12-03T10:00:00.000000",
		"planner//0/1970-01-01T00:00:00.001000",
		"implementer/a/2/2026-12-02T07:59:59.999000",
		"tester/a/3/2026-12-02T08:00:00.000000",
		"implementer/b/1/2026-12-04T10:00:00.000000",
		"implementer/c/1/2026-12-02T09:00:00.000000",
		"implementer/d/1/2026-12-02T06:00:00.124000",
		"merger/e/7/2026-11-30T06:00:00.000000",
		"implementer/f/0/1970-01-01T00:00:00.001000",
		"reviewer/f/4/1970-01-01T00:00:00.001000",
		"implementer/g/1/2026-12-01T05:59:59.999000",
		"tester/g/2/2026-12-01T06:00:00.000000",
		"implementer/h/1/2026-12-01T04:59:59.999000",
		"tester/h/2/2026-12-01T05:00:00.000000",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("after the backfill the rows are %v, want %v", got, want)
	}
}
