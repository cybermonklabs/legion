package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const selectedClaimsMigrationVersion = 20261229083200
const selectedClaimsMigrationLockBudget = 15 * time.Second

func selectedClaimsMigrationStores(t *testing.T) (*Store, migrations.Migration, *Store) {
	t.Helper()
	ctx := t.Context()
	dsn := emptyDatabase(t)
	st, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	st.Pool().UseProject(testProject)
	t.Cleanup(st.Close)
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(all, func(migration migrations.Migration) bool {
		return migration.Version == selectedClaimsMigrationVersion
	})
	if at < 0 {
		t.Fatalf("no embedded migration is version %d", selectedClaimsMigrationVersion)
	}
	if _, err := st.migrate(ctx, all[:at]); err != nil {
		t.Fatalf("migrate to the release before selected claim states: %v", err)
	}
	other, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	other.Pool().UseProject("OTHER")
	t.Cleanup(other.Close)
	execAll(t, other,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ('OTHER-1', 'OTHER-1', 'OTHER', 'other project', 'implementing', 1, 'in_progress', 'A', 1)`,
		`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ('legion-other-other-1-a', 'OTHER', 'OTHER-1', 'OTHER-1', 'implementer', 1,
				'', '', 'idle', 0, 0, 0, 0)`)
	return st, all[at], other
}

func selectedClaimsMigrationWriter(t *testing.T, other *Store, statement string) pgx.Tx {
	t.Helper()
	writer, err := other.Pool().BeginTx(pg.InClass(t.Context(), pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Rollback(context.Background()) })
	tag, err := writer.Exec(t.Context(), statement)
	if err != nil {
		t.Fatalf("the other project's first write: %v", err)
	}
	if tag.RowsAffected() != 1 {
		t.Fatalf("the other project's first write affected %d rows, want 1", tag.RowsAffected())
	}
	return writer
}

type selectedClaimsMigrationOutcome struct {
	ran bool
	err error
}

func selectedClaimsMigrationState(t *testing.T, st *Store, installed bool) {
	t.Helper()
	var table, functions, pendingFunction, refresh, visibleAt bool
	var triggers, pendingTriggers int
	if err := st.Pool().QueryRow(t.Context(), `select
		to_regclass('selected_claim_states') is not null,
		to_regprocedure('selected_claims_mark_dirty()') is not null
			or to_regprocedure('selected_claims_mark_issue(text,boolean)') is not null,
		to_regprocedure('selected_claims_mark_pending()') is not null,
		(select count(*) from pg_trigger where tgname = 'selected_claims_dirty'),
		(select count(*) from pg_trigger where tgname = 'selected_claims_pending'
			and tgrelid = 'outbox'::regclass and not tgdeferrable and not tginitdeferred),
		position('selected_claims_refresh' in pg_get_indexdef('outbox_project_kind_due'::regclass)) > 0,
		exists (select 1 from pg_attribute where attrelid = 'state_publication'::regclass
			and attname = 'claims_visible_at' and not attisdropped)`).Scan(
		&table, &functions, &pendingFunction, &triggers, &pendingTriggers, &refresh, &visibleAt); err != nil {
		t.Fatalf("read the selected-state migration's schema: %v", err)
	}
	wantTriggers, wantPendingTriggers := 0, 0
	if installed {
		wantTriggers, wantPendingTriggers = 6, 1
	}
	if table != installed || functions != installed || pendingFunction != installed || triggers != wantTriggers ||
		pendingTriggers != wantPendingTriggers || refresh != installed || visibleAt != installed {
		t.Fatalf("selected-state schema = table %t, mark functions %t, pending function %t, dirty triggers %d, pending triggers %d, refresh index %t, claims_visible_at %t; want installed %t with %d dirty and %d pending triggers",
			table, functions, pendingFunction, triggers, pendingTriggers, refresh, visibleAt, installed, wantTriggers, wantPendingTriggers)
	}
}

func TestSelectedClaimMigrationLetsForeignProjectWritersFinish(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		firstSQL  string
		waitTable string
	}{
		{"issue writer", `update issues set moved_at = now() where key = 'OTHER-1' and moved_at <= now()`, "issues"},
		{"outbox writer", `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('supervise', 'OTHER-1', '{}', 0, now(), '')`, "outbox"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			st, migration, other := selectedClaimsMigrationStores(t)
			writer := selectedClaimsMigrationWriter(t, other, tc.firstSQL)
			writerPID := int32(writer.Conn().PgConn().PID())
			applied := make(chan selectedClaimsMigrationOutcome, 1)
			go func() {
				ran, err := st.apply(ctx, migration)
				applied <- selectedClaimsMigrationOutcome{ran: ran, err: err}
			}()
			testwait.WithinPolling(t, selectedClaimsMigrationLockBudget, testwait.Poll,
				"the migration to hold claims while waiting on the other project's "+tc.waitTable, func() bool {
					select {
					case got := <-applied:
						t.Fatalf("the migration ended before the other project's second write: applied %t, %v", got.ran, got.err)
					default:
					}
					var waiting bool
					if err := st.Pool().QueryRow(ctx, `select exists (
						select 1 from pg_locks waiting
						where waiting.locktype = 'relation' and waiting.relation = to_regclass($1)
							and not waiting.granted and $2::int = any(pg_blocking_pids(waiting.pid))
							and exists (select 1 from pg_locks held where held.pid = waiting.pid
								and held.locktype = 'relation' and held.relation = 'claims'::regclass
								and held.mode = 'ShareRowExclusiveLock' and held.granted))`,
						tc.waitTable, writerPID).Scan(&waiting); err != nil {
						t.Fatalf("observe the migration's inverted table locks: %v", err)
					}
					return waiting
				})
			finished := make(chan error, 1)
			go func() {
				tag, err := writer.Exec(ctx, `update claims set state = 'working'
					where token = 'legion-other-other-1-a'`)
				if err == nil && tag.RowsAffected() != 1 {
					err = fmt.Errorf("the other project's second write affected %d claims, want 1", tag.RowsAffected())
				}
				if err == nil {
					err = writer.Commit(ctx)
				}
				finished <- err
			}()
			if err := testwait.ReceiveWithin(t, 2*time.Second, "the other project's two writes to commit",
				"each failed migration attempt must release claims before retrying", finished); err != nil {
				t.Fatalf("the other project's second write and commit: %v", err)
			}
			got := testwait.ReceiveWithin(t, selectedClaimsMigrationLockBudget+2*time.Second,
				"the migration to commit after the other project", "the lock retry must finish within its budget", applied)
			if !got.ran || got.err != nil {
				t.Fatalf("the migration after the other project's writes: applied %t, %v", got.ran, got.err)
			}
			selectedClaimsMigrationState(t, st, true)
		})
	}
}

func TestSelectedClaimMigrationRollsBackWhenOutboxLockBudgetIsSpent(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	st, migration, other := selectedClaimsMigrationStores(t)
	writer := selectedClaimsMigrationWriter(t, other,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('supervise', 'OTHER-1', '{}', 0, now(), '')`)
	started := time.Now()
	applied := make(chan selectedClaimsMigrationOutcome, 1)
	go func() {
		ran, err := st.apply(ctx, migration)
		applied <- selectedClaimsMigrationOutcome{ran: ran, err: err}
	}()
	got := testwait.ReceiveWithin(t, selectedClaimsMigrationLockBudget+2*time.Second,
		"the migration beside an outbox writer that stays open", "outbox index locks must share the migration's bound", applied)
	elapsed := time.Since(started)
	var pgErr *pgconn.PgError
	if got.ran || !errors.As(got.err, &pgErr) || pgErr.Code != "55P03" {
		t.Fatalf("migration with its outbox lock budget spent: applied %t, %v after %s; want 55P03", got.ran, got.err, elapsed)
	}
	if elapsed < selectedClaimsMigrationLockBudget {
		t.Errorf("migration gave up after %s, before its %s lock budget", elapsed, selectedClaimsMigrationLockBudget)
	}
	selectedClaimsMigrationState(t, st, false)
	var recorded bool
	if err := st.Pool().QueryRow(ctx, `select exists (select 1 from schema_version where version = $1::bigint)`,
		selectedClaimsMigrationVersion).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	if recorded {
		t.Error("the failed migration recorded its version")
	}
	if err := writer.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if ran, err := st.apply(ctx, migration); !ran || err != nil {
		t.Fatalf("apply after the outbox writer ends: applied %t, %v", ran, err)
	}
	selectedClaimsMigrationState(t, st, true)
}

func TestSelectedClaimMigrationRestoresLocalLockTimeout(t *testing.T) {
	t.Parallel()
	st, migration, _ := selectedClaimsMigrationStores(t)
	ctx := t.Context()
	tx, err := st.Pool().BeginTx(pg.InClass(ctx, pg.ClassBoot), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, `set local lock_timeout = '3s'`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, migration.SQL); err != nil {
		t.Fatalf("apply with a caller's local lock timeout: %v", err)
	}
	var timeout string
	if err := tx.QueryRow(ctx, `show lock_timeout`).Scan(&timeout); err != nil {
		t.Fatal(err)
	}
	if timeout != "3s" {
		t.Errorf("local lock timeout after migration = %q, want 3s", timeout)
	}
	var index string
	if err := tx.QueryRow(ctx, `select pg_get_indexdef('outbox_project_kind_due'::regclass)`).Scan(&index); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(index, "selected_claims_refresh") {
		t.Errorf("the rebuilt due index excludes selected_claims_refresh: %s", index)
	}
}

func applySelectedClaimsMigration(t *testing.T, st *Store, migration migrations.Migration) {
	t.Helper()
	if ran, err := st.apply(t.Context(), migration); !ran || err != nil {
		t.Fatalf("apply the selected-state migration: applied %t, %v", ran, err)
	}
}

func startSelectedClaimsWayBack(t *testing.T, st *Store) (int32, <-chan error) {
	t.Helper()
	block := wayBackOf(t, selectedClaimsMigrationVersion, "the selected claim states")
	conn := openWayBackConn(t, st).conn
	pid := int32(conn.PgConn().PID())
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		_, err := conn.Exec(ctx, block)
		ended <- err
	}()
	t.Cleanup(func() {
		cancel()
		<-stopped
	})
	return pid, ended
}

func TestSelectedClaimWayBackLetsForeignProjectTransactionsFinish(t *testing.T) {
	t.Parallel()
	const claimWrite = `update claims set state = 'working' where token = 'legion-other-other-1-a'`
	for _, tc := range []struct {
		name      string
		firstSQL  string
		waitTable string
		secondSQL string
	}{
		{"issue writer", `update issues set moved_at = now() where key = 'OTHER-1' and moved_at <= now()`, "issues", claimWrite},
		{"state publisher", `insert into state_publication (project) values ('OTHER')`, "state_publication",
			`select state from claims where token = 'legion-other-other-1-a'`},
		{"outbox writer", `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('selected_claims_refresh', 'OTHER-1', '{"dueAt":"2026-12-29T00:00:00Z"}', 0, now(), '')`, "outbox", claimWrite},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st, migration, other := selectedClaimsMigrationStores(t)
			applySelectedClaimsMigration(t, st, migration)
			writer := selectedClaimsMigrationWriter(t, other, tc.firstSQL)
			writerPID := int32(writer.Conn().PgConn().PID())
			backPID, ended := startSelectedClaimsWayBack(t, st)
			testwait.WithinPolling(t, selectedClaimsMigrationLockBudget, testwait.Poll,
				"the way back to hold claims while waiting on the other project's "+tc.waitTable, func() bool {
					select {
					case err := <-ended:
						t.Fatalf("the way back ended before the other project's second statement: %v", err)
					default:
					}
					var waiting bool
					if err := st.Pool().QueryRow(ctx, `select exists (
						select 1 from pg_locks waiting
						where waiting.pid = $1 and waiting.locktype = 'relation' and waiting.relation = to_regclass($2)
							and not waiting.granted and $3::int = any(pg_blocking_pids(waiting.pid))
							and exists (select 1 from pg_locks held where held.pid = waiting.pid
								and held.locktype = 'relation' and held.relation = 'claims'::regclass
								and held.mode = 'AccessExclusiveLock' and held.granted))`,
						backPID, tc.waitTable, writerPID).Scan(&waiting); err != nil {
						t.Fatalf("observe the way back's inverted table locks: %v", err)
					}
					return waiting
				})
			finished := make(chan error, 1)
			go func() {
				tag, err := writer.Exec(ctx, tc.secondSQL)
				if err == nil && tag.RowsAffected() != 1 {
					err = fmt.Errorf("the other project's second statement reached %d claims, want 1", tag.RowsAffected())
				}
				if err == nil {
					err = writer.Commit(ctx)
				}
				finished <- err
			}()
			if err := testwait.ReceiveWithin(t, 2*time.Second, "the other project's transaction to commit",
				"each failed way-back attempt must release claims before retrying", finished); err != nil {
				t.Fatalf("the other project's second statement and commit: %v", err)
			}
			if err := testwait.ReceiveWithin(t, selectedClaimsMigrationLockBudget+2*time.Second,
				"the way back to commit after the other project", "the lock retry must finish within its budget", ended); err != nil {
				t.Fatalf("the way back after the other project's transaction: %v", err)
			}
			selectedClaimsMigrationState(t, st, false)
			if left := rowsAsText(t, st, `select issue from outbox where kind = 'selected_claims_refresh'`); len(left) != 0 {
				t.Errorf("the way back left refresh rows of %q, which the release before cannot decode", left)
			}
		})
	}
}

func TestSelectedClaimWayBackChangesNothingWhenItsLockBudgetIsSpent(t *testing.T) {
	t.Parallel()
	st, migration, other := selectedClaimsMigrationStores(t)
	const supervise = `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('supervise', 'OTHER-1', '{}', 0, now(), '')`
	execAll(t, other, supervise)
	before := databaseState(t, st)
	applySelectedClaimsMigration(t, st, migration)
	execAll(t, other,
		`insert into selected_claim_states (project, issue, unrecorded) values ('OTHER', 'OTHER-1', true)`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('selected_claims_refresh', 'OTHER-1', '{"dueAt":"2026-12-29T00:00:00Z"}', 0, now(), '')`)
	installed := databaseState(t, st)
	writer := selectedClaimsMigrationWriter(t, other, supervise)
	started := time.Now()
	_, ended := startSelectedClaimsWayBack(t, st)
	err := testwait.ReceiveWithin(t, selectedClaimsMigrationLockBudget+2*time.Second,
		"the way back beside an outbox writer that stays open", "the way back's locks must share one bound", ended)
	elapsed := time.Since(started)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
		t.Fatalf("way back with its lock budget spent: %v after %s; want 55P03", err, elapsed)
	}
	if elapsed < selectedClaimsMigrationLockBudget {
		t.Errorf("way back gave up after %s, before its %s lock budget", elapsed, selectedClaimsMigrationLockBudget)
	}
	if extra, missing := shapeDiff(databaseState(t, st), installed); len(extra)+len(missing) != 0 {
		t.Fatalf("the way back that gave up left %q the database did not hold, and took %q", extra, missing)
	}
	if err := writer.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, ended = startSelectedClaimsWayBack(t, st)
	if err := testwait.ReceiveWithin(t, selectedClaimsMigrationLockBudget+2*time.Second,
		"the way back once the outbox writer ends", "nothing holds its locks", ended); err != nil {
		t.Fatalf("way back after the outbox writer ends: %v", err)
	}
	if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) != 0 {
		t.Errorf("after the way back the database holds %q it did not before the migration, and lacks %q", extra, missing)
	}
	applySelectedClaimsMigration(t, st, migration)
	selectedClaimsMigrationState(t, st, true)
	if err := Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('state_change', 'RESTORED', '{}', 0, now(), '')`); err != nil {
			return err
		}
		return expectPendingSelectedClaimWork(ctx, t, tx, true, "RESTORED")
	}); err != nil {
		t.Fatalf("pending state discovery after the way back and reapplication: %v", err)
	}
}

func TestSelectedClaimWayBackRestoresLocalLockTimeout(t *testing.T) {
	t.Parallel()
	st, migration, _ := selectedClaimsMigrationStores(t)
	applySelectedClaimsMigration(t, st, migration)
	block := wayBackOf(t, selectedClaimsMigrationVersion, "the selected claim states")
	body, begins := strings.CutPrefix(block, "begin;\n")
	body, commits := strings.CutSuffix(body, "\ncommit;")
	if !begins || !commits {
		t.Fatalf("the way back is not one transaction:\n%s", block)
	}
	ctx := t.Context()
	tx, err := st.Pool().BeginTx(pg.InClass(ctx, pg.ClassBoot), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, `set local lock_timeout = '3s'`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, body); err != nil {
		t.Fatalf("run the way back in a group with a local lock timeout: %v", err)
	}
	var timeout string
	if err := tx.QueryRow(ctx, `show lock_timeout`).Scan(&timeout); err != nil {
		t.Fatal(err)
	}
	if timeout != "3s" {
		t.Errorf("local lock timeout after the way back = %q, want 3s", timeout)
	}
}
