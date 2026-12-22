package store

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/lockwaittest"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// 20261221145941 sets completed_at on the rows that hold a commit or a record at the zero time. Its
// update re-checks both on the row it writes, so under READ COMMITTED a row another transaction
// changed and committed while the update waited on its lock keeps what that transaction wrote
// (PostgreSQL re-evaluates the update's own WHERE on the newest row version), and the backfill
// records it as no row it set. The writer stands for a daemon of another project on the same
// database, which runs while one daemon boots and migrates: it takes the implementer's completion
// again (a real time), or clears the row as a start's clearHandoff does, while the update waits.
func TestTheBackfillLeavesARowACompletionTakenMeanwhileWrote(t *testing.T) {
	t.Parallel()
	backfillBeside(t, "completion", true)
}

// The clear of a handoff committed while the backfill waits on the row leaves it with no
// completion, and the backfill sets none on it.
func TestTheBackfillLeavesARowAClearMeanwhileEmptied(t *testing.T) {
	t.Parallel()
	backfillBeside(t, "clear", true)
}

// The control: the same completion committed before the backfill runs, which the backfill's first
// read already sees.
func TestTheBackfillLeavesARowACompletionTakenBeforeWrote(t *testing.T) {
	t.Parallel()
	backfillBeside(t, "completion", false)
}

// backfillBeside runs the backfill on a store of the release before whose implementer's row holds a
// commit at the zero time, while a writer on another connection takes that row's completion again
// or clears it: committed while the backfill waits on the row where during is true, else before it.
func backfillBeside(t *testing.T, write string, during bool) {
	t.Helper()
	ctx := context.Background()
	dsn := emptyDatabase(t)
	st, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open the empty database: %v", err)
	}
	t.Cleanup(st.Close)
	migrateThrough(t, st, migrations.PhaseCompletedAtBackfill-1)
	for _, statement := range []string{
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ('LEGION-208', 'LEGION-208', 'LEGION', 'root', 'implementing', 1, 'in_progress', 'A', 1)`,
		`insert into phases (issue, role, claim, handoff_commit, verdict, step_task, step_place)
			values ('LEGION-208', 'implementer', 'legion-LEGION-208-implementer', 'c-old', '', 'default', 2)`,
	} {
		if _, err := st.Pool().Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(all, func(m migrations.Migration) bool { return m.Version == migrations.PhaseCompletedAtBackfill })
	if at < 0 {
		t.Fatalf("no embedded migration has the version %d", migrations.PhaseCompletedAtBackfill)
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	statement := `update phases set handoff_commit = 'c-new', completed_at = $1 where issue = 'LEGION-208' and role = 'implementer'`
	args := []any{time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)}
	want := []string{"c-new/2026-12-20T12:00:00.000000"}
	if write == "clear" {
		statement = `update phases set handoff_commit = '', handoff_record = '', completed_at = $1 where issue = 'LEGION-208' and role = 'implementer'`
		args = []any{time.Time{}}
		want = []string{"/0001-01-01T00:00:00.000000"}
	}
	writer, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback(ctx) }()
	if _, err := writer.Exec(ctx, statement, args...); err != nil {
		t.Fatal(err)
	}
	if !during {
		if err := writer.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	done := make(chan error, 1)
	go func() {
		_, err := st.apply(ctx, all[at])
		done <- err
	}()
	if during {
		// Wait, at testwait's pace, until the migration's backend waits on the writer's row lock. An
		// apply that ends first stops the wait with no backend read as waiting.
		waiting := testwait.Until(t, "the migration to wait on the writer's row", func() (int, bool) {
			if len(done) > 0 {
				return 0, true
			}
			var waiting int
			if err := pool.QueryRow(ctx, `select count(*) from pg_stat_activity
				where datname = current_database() and query like '%phase_completed_at_backfill%' and `+lockwaittest.Waiting).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			return waiting, waiting > 0
		})
		if waiting == 0 {
			t.Fatalf("the migration ended (%v) before it waited on the writer's row", <-done)
		}
		if err := writer.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := <-done; err != nil {
		t.Fatalf("apply the backfill: %v", err)
	}
	got := rowsAsText(t, st, `select handoff_commit || '/' || to_char(completed_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US')
		from phases where issue = 'LEGION-208' and role = 'implementer'`)
	recorded := rowsAsText(t, st, `select role || '/' || to_char(completed_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US') from phase_completed_at_backfill`)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the writer's %s committed while the backfill waited on the row, which then holds %v, want %v: the row no longer held a completion at the zero time when the backfill set it",
			write, got, want)
	}
	if len(recorded) != 0 {
		t.Fatalf("the backfill recorded %v as a row it set, want none: its way back would put the zero time on it", recorded)
	}
}
