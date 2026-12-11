package store_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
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
		if strings.Contains(statement, "pg_advisory_xact_lock") {
			count++
		}
	}
	return count
}

func TestShippedLockEntriesCountQueriesAndPrepares(t *testing.T) {
	ctx := context.Background()
	counter := &lockStatementCounter{}
	st, err := store.OpenTraced(ctx, testdb.Database(t, "lock_statement_count"), counter)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	reg := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	st.Pool().SetLockObserver(reg.LockObserver())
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
		name                            string
		queries, prepares, totalQueries int
		fact                            bool
		call                            func(context.Context, pgx.Tx) error
	}{
		{"intake", 1, 1, 1, true, intake.SerializeFacts},
		{"lifecycle", 1, 1, 1, true, treelifecycle.Serialize},
		{"claim", 2, 2, 3, false, func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := records.ClaimRow(ctx, tx, id, time.Now(), time.Minute)
			return err
		}},
		{"pause", 1, 1, 1, false, func(ctx context.Context, tx pgx.Tx) error { return store.LockIssueForPause(ctx, tx, "LEGION-208") }},
	} {
		t.Run(row.name, func(t *testing.T) {
			err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				if err := tx.Conn().DeallocateAll(ctx); err != nil {
					return err
				}
				if row.fact {
					q, p := len(counter.queries), len(counter.prepares)
					if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock(hashtext('legion.apply_fact'))"); err != nil {
						return err
					}
					if gotQ, gotP := lockStatements(counter.queries[q:]), lockStatements(counter.prepares[p:]); gotQ != 1 || gotP != 0 {
						t.Errorf("original fact lock: %d queries and %d prepares, want 1 and 0", gotQ, gotP)
					}
				}
				q, p := len(counter.queries), len(counter.prepares)
				if err := row.call(ctx, tx); err != nil {
					return err
				}
				if gotQ, gotP := lockStatements(counter.queries[q:]), lockStatements(counter.prepares[p:]); gotQ != row.queries || gotP != row.prepares {
					t.Errorf("first take: %d queries and %d prepares, want %d and %d", gotQ, gotP, row.queries, row.prepares)
				}
				if got := len(counter.queries) - q; got != row.totalQueries {
					t.Errorf("first call sent %d total queries, want %d", got, row.totalQueries)
				}
				q, p = len(counter.queries), len(counter.prepares)
				if err := row.call(ctx, tx); err != nil {
					return err
				}
				if gotQ, gotP := lockStatements(counter.queries[q:]), lockStatements(counter.prepares[p:]); gotQ != row.queries || gotP != 0 {
					t.Errorf("repeat take: %d queries and %d prepares, want %d and 0", gotQ, gotP, row.queries)
				}
				if got := len(counter.queries) - q; got != row.totalQueries {
					t.Errorf("repeat call sent %d total queries, want %d", got, row.totalQueries)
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
	config, err := pgxpool.ParseConfig(testdb.Database(t, "raw_fact_lock"))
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
	if err := intake.SerializeFacts(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if err := treelifecycle.Serialize(ctx, tx); err != nil {
		t.Fatal(err)
	}
	var held int
	if err := tx.QueryRow(ctx, "select count(*) from pg_locks where pid=pg_backend_pid() and locktype='advisory' and granted").Scan(&held); err != nil {
		t.Fatal(err)
	}
	if held != 1 {
		t.Fatalf("raw pgx transaction holds %d advisory locks, want one", held)
	}
}
