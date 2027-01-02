package store

import (
	"bytes"
	"context"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const decisionsStepGoneVersion = 20270102031700

func TestTheMigrationRemovesEachRowOfTheDecisionsStepAndSaysHowMany(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var logged bytes.Buffer
	pool, err := pg.Open(ctx, emptyDatabase(t), pg.WithLog(slog.New(slog.NewTextHandler(&logged, nil))))
	if err != nil {
		t.Fatalf("open the empty database: %v", err)
	}
	store := &Store{pool: wrapPool(pool)}
	t.Cleanup(store.Close)
	store.Pool().UseProject(testProject)
	migrateThrough(t, store, decisionsStepGoneVersion-1)
	execAll(t, store,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('LEGION-1', 'LEGION-1', 'LEGION', 'both steps', 'admitted', 1, 'in_progress', 'A', 1),
			('LEGION-2', 'LEGION-2', 'LEGION', 'the old step alone', 'done', 1, 'done', 'B', 1),
			('LEGION-3', 'LEGION-3', 'LEGION', 'no old step', 'admitted', 1, 'in_progress', 'C', 1)`,
		`update issues set ready_pending_step = 'decisions', ready_pending_version = 2 where key = 'LEGION-1'`,
		`update issues set ready_pending_step = 'criteria', ready_pending_version = 1 where key = 'LEGION-3'`,
		`insert into design_gates (issue, step, artifact_id, latest_version, approved_version) values
			('LEGION-1', 'decisions', 'doc-1-decisions', 3, 2), ('LEGION-1', 'spec', 'doc-1-spec', 4, 4),
			('LEGION-2', 'decisions', 'doc-2-decisions', 1, null), ('LEGION-3', 'criteria', 'doc-3-criteria', 1, null)`,
		`insert into readmitted_approvals (issue, step, approved_version, latest_version) values
			('LEGION-1', 'decisions', 2, 3), ('LEGION-3', 'criteria', 1, 2)`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
			('design_gates_publish', 'LEGION-1', '{"issue":"LEGION-1","open":true,"gates":[{"step":"decisions","artifactId":"doc-1-decisions","holds":false},{"step":"spec","artifactId":"doc-1-spec","holds":true}]}', 2, now(), 'refused'),
			('design_gates_publish', 'LEGION-2', '{"issue":"LEGION-2","gates":[{"step":"decisions","artifactId":"doc-2-decisions"}]}', 0, now(), ''),
			('design_gates_publish', 'LEGION-3', '{"issue":"LEGION-3","gates":[{"step":"criteria","artifactId":"doc-3-criteria"}]}', 0, now(), '')`)
	holds := func(when string, want map[string][]string) {
		t.Helper()
		got := map[string][]string{
			"design_gates":         rowsAsText(t, store, `select issue || ' ' || step || ' ' || coalesce(approved_version::text, '-') from design_gates order by 1`),
			"readmitted_approvals": rowsAsText(t, store, `select issue || ' ' || step from readmitted_approvals order by 1`),
			"issues":               rowsAsText(t, store, `select key || ' ' || coalesce(ready_pending_step, '-') || ' ' || coalesce(ready_pending_version::text, '-') from issues order by key`),
			"outbox":               rowsAsText(t, store, `select payload::text || ' ' || attempts || ' ' || last_error from outbox order by id`),
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s the store holds %v, want %v", when, got, want)
		}
	}

	if applied := migrateThrough(t, store, decisionsStepGoneVersion); applied != 1 {
		t.Fatalf("the upgrade applied %d migrations, want it alone", applied)
	}
	left := map[string][]string{
		"design_gates":         {"LEGION-1 spec 4", "LEGION-3 criteria -"},
		"readmitted_approvals": {"LEGION-3 criteria"},
		"issues":               {"LEGION-1 - -", "LEGION-2 - -", "LEGION-3 criteria 1"},
		"outbox": {
			`{"open": true, "gates": [{"step": "spec", "holds": true, "artifactId": "doc-1-spec"}], "issue": "LEGION-1"} 2 refused`,
			`{"gates": [], "issue": "LEGION-2"} 0 `,
			`{"gates": [{"step": "criteria", "artifactId": "doc-3-criteria"}], "issue": "LEGION-3"} 0 `,
		},
	}
	holds("after the migration", left)
	if log := logged.String(); strings.Count(log, "level=WARN") != 1 || !strings.Contains(log, "20270102031700_decisions_step_gone.up.sql") ||
		!strings.Contains(log, "2 design gates, 1 kept approvals, 2 queued publications, 1 pending steps; approved: LEGION-1 document doc-1-decisions version 2") {
		t.Fatalf("the daemon logged %q, want one warning with the migration, what it removed and the one document with an approval", log)
	}

	if err := runWayBack(t, store, wayBackOf(t, decisionsStepGoneVersion, "the release before the rows of the decisions step go")); err != nil {
		t.Fatalf("run the way back: %v", err)
	}
	logged.Reset()
	if applied := migrateThrough(t, store, decisionsStepGoneVersion); applied != 1 {
		t.Fatalf("the roll forward applied %d migrations, want it alone", applied)
	}
	holds("after the way back and the migration again", left)
	if log := logged.String(); strings.Count(log, "level=WARN") != 1 ||
		!strings.Contains(log, "0 design gates, 0 kept approvals, 0 queued publications, 0 pending steps; approved: none") {
		t.Fatalf("the daemon logged %q over a store with no row of the step, want one warning that says so", log)
	}
}

func TestTheDecisionsMigrationHoldsUpNoOtherDaemonWhileItWaitsForARow(t *testing.T) {
	t.Parallel()
	const (
		issue       = `update issues set title = title where key = 'LEGION-1'`
		publication = `update outbox set attempts = attempts where issue = 'LEGION-1'`
	)
	for _, tc := range []struct{ name, held, written, longest string }{
		{"an issue is held, and its publication stays free", issue, publication, "50ms"},
		{"a publication is held, and its issue is free again within a second", publication, issue, "1s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			st, migration, other := storesBeforeMigration(t, decisionsStepGoneVersion)
			execAll(t, st,
				`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, ready_pending_step, ready_pending_version)
					values ('LEGION-1', 'LEGION-1', 'LEGION', 'the old step', 'admitted', 1, 'in_progress', 'A', 1, 'decisions', 1)`,
				`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
					('design_gates_publish', 'LEGION-1', '{"issue":"LEGION-1","gates":[{"step":"decisions","artifactId":"doc-1-decisions"}]}', 0, now(), '')`)
			write := func(statement, longest string) (pgx.Tx, error) {
				tx, err := other.Pool().BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
				if err != nil {
					t.Fatalf("begin a write beside the migration: %v", err)
				}
				t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
				if _, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true)`, longest); err != nil {
					t.Fatalf("bound the lock wait of a write: %v", err)
				}
				_, err = tx.Exec(ctx, statement)
				return tx, err
			}
			holder, err := write(tc.held, "0")
			if err != nil {
				t.Fatalf("hold the row: %v", err)
			}
			applied := make(chan error, 1)
			go func() {
				_, err := st.apply(ctx, migration)
				applied <- err
			}()
			testwait.Eventually(t, "the migration to wait for the held row", func() bool {
				return slices.Equal(rowsAsText(t, other, `select 'waits' where exists (select from pg_stat_activity where $1::int = any(pg_blocking_pids(pid)))`,
					int32(holder.Conn().PgConn().PID())), []string{"waits"})
			})
			for range 20 {
				tx, err := write(tc.written, tc.longest)
				if err != nil {
					t.Fatalf("a write of a row that the other daemon does not hold, beside the waiting migration: %v; want its lock within %s", err, tc.longest)
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatalf("commit the write: %v", err)
				}
				time.Sleep(100 * time.Millisecond)
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatalf("let the held row go: %v", err)
			}
			if err := testwait.Receive(t, "the migration once the held row is free", applied); err != nil {
				t.Fatalf("the migration once the held row is free: %v", err)
			}
			if left := rowsAsText(t, st, `select key from issues where ready_pending_step is not null union all select payload::text from outbox where payload::text like '%decisions%'`); len(left) != 0 {
				t.Fatalf("the migration left %q", left)
			}
		})
	}
}
