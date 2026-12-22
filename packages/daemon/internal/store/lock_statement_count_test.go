package store_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

type lockStatementCounter struct{ queries, prepares []string }

func (c *lockStatementCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	c.queries = append(c.queries, data.SQL)
	return ctx
}

func (*lockStatementCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (c *lockStatementCounter) TracePrepareStart(ctx context.Context, _ *pgx.Conn, data pgx.TracePrepareStartData) context.Context {
	c.prepares = append(c.prepares, data.SQL)
	return ctx
}

func (*lockStatementCounter) TracePrepareEnd(context.Context, *pgx.Conn, pgx.TracePrepareEndData) {}

func lockStatements(sql []string) int {
	count := 0
	for _, statement := range sql {
		if strings.Contains(statement, "pg_advisory_xact_lock") || strings.Contains(statement, "legion_take_trees(") || strings.Contains(statement, "legion_take_exclusive(") {
			count++
		}
	}
	return count
}

func TestShippedLockEntriesCountQueriesAndPrepares(t *testing.T) {
	ctx := context.Background()
	counter := &lockStatementCounter{}
	reg := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	st, err := store.OpenGated(ctx, testdb.Database(t, "lock_statement_count"), pg.Gate{}, counter, pg.WithLockObserver(reg.LockObserver()))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	st.Pool().UseProject("TEST")
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	records := record.NewStore()
	var id int64
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		row, err := record.NewOutboxRow("LEGION-208", record.Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: "tree", CatchUp: &record.CatchUp{Generation: 1, Launch: 1}}, time.Now())
		if err != nil {
			return err
		}
		id, err = records.EnqueueID(ctx, tx, row)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name                string
		locks, totalQueries int
		call                func(context.Context, pgx.Tx) error
	}{
		// The two lock SELECTs, the readable-row SELECT, then the conditional UPDATE.
		{"claim", 2, 4, func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := records.ClaimRow(ctx, tx, id, time.Now(), time.Minute)
			return err
		}},
		{"take_each", 1, 1, func(ctx context.Context, tx pgx.Tx) error {
			return pg.TakeLockEach(ctx, tx, pg.KeyOutboxCatchUp, id, string(record.OutboxKindNotice))
		}},
		{"pause", 1, 1, func(ctx context.Context, tx pgx.Tx) error { return store.LockIssueForPause(ctx, tx, "LEGION-208") }},
	} {
		t.Run(row.name, func(t *testing.T) {
			err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				if err := tx.Conn().DeallocateAll(ctx); err != nil {
					return err
				}
				for _, prepares := range []int{row.locks, 0} {
					q, p := len(counter.queries), len(counter.prepares)
					if err := row.call(ctx, tx); err != nil {
						return err
					}
					if gotQ, gotP := lockStatements(counter.queries[q:]), lockStatements(counter.prepares[p:]); gotQ != row.locks || gotP != prepares {
						t.Errorf("take: %d lock queries and %d lock prepares, want %d and %d", gotQ, gotP, row.locks, prepares)
					}
					if got := len(counter.queries) - q; got != row.totalQueries {
						t.Errorf("call sent %d total queries, want %d", got, row.totalQueries)
					}
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
	for _, row := range []struct {
		name  string
		scope treelock.Scope
	}{{"tree", treelock.ForTrees("LEGION-208")}, {"barrier", treelock.Exclusive()}} {
		t.Run(row.name, func(t *testing.T) {
			q, p := len(counter.queries), len(counter.prepares)
			err := store.TransactScoped(ctx, st.Pool(), row.name, row.scope, func(ctx context.Context, tx pgx.Tx) error {
				// The scoped runner replaced intake and lifecycle's global sends.
				// Each scope emits one SQL call, once, before entering the body.
				if gotQ, gotP := lockStatements(counter.queries[q:]), lockStatements(counter.prepares[p:]); gotQ != 1 || gotP != 1 {
					t.Errorf("scoped opening: %d lock queries and %d prepares, want one of each", gotQ, gotP)
				}
				if got := len(counter.queries) - q; got != 1 {
					t.Errorf("scoped opening sent %d queries before its body, want 1", got)
				}
				q, p := len(counter.queries), len(counter.prepares)
				if err := treelock.Take(ctx, tx, row.scope); err != nil {
					return err
				}
				if len(counter.queries) != q || len(counter.prepares) != p {
					t.Error("re-entering the same scoped hold sent or prepared SQL")
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestNeutralLockHelperAcceptsRawPgxTx(t *testing.T) {
	ctx := context.Background()
	config, err := pgxpool.ParseConfig(testdb.Database(t, "raw_registry_lock"))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.ConnectConfig(ctx, config.ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := pg.TakeLock(ctx, tx, pg.KeyPauseIssue, "LEGION-208"); err != nil {
		t.Fatal(err)
	}
	if err := store.LockIssueForPause(ctx, tx, "LEGION-208"); err != nil {
		t.Fatal(err)
	}
	var total, expected int
	if err := tx.QueryRow(ctx, `select count(*), count(*) filter (where objsubid = 2
		and classid::bigint = (hashtext('legion.pause.issue')::bigint & 4294967295)
		and objid::bigint = (hashtext('LEGION-208')::bigint & 4294967295))
		from pg_locks where pid = pg_backend_pid() and locktype = 'advisory' and granted`).Scan(&total, &expected); err != nil {
		t.Fatal(err)
	}
	if total != 1 || expected != 1 {
		t.Fatalf("raw pgx transaction holds %d advisory locks (%d on expected pair), want one on that pair", total, expected)
	}
}
