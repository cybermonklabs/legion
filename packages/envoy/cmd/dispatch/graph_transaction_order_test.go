//go:build multiprocess

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// TestAGraphTransactionTakesGatesThenNodeLocksThenItsPosition drives two schedules against the
// inert graph close through the store's exported API on a real database.
// deferred-flush-actual-groups checks which deferrable groups the commit path flushes and that
// their triggers fire before the seal. deferred-tail-before-position holds a commit inside its
// flush while a disjoint graph transaction commits. Statement traces and recorded rows prove
// those orderings; these schedules do not prove position publication.
func TestAGraphTransactionTakesGatesThenNodeLocksThenItsPosition(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("deferred-flush-actual-groups", func(t *testing.T) {
		t.Run("empty list", func(t *testing.T) {
			db, traced, trace := orderStore(t)
			orderExec(t, db, "create schema order_empty", "create table order_empty.plain_rows (id bigint)")
			tx := orderOpen(t, ctx, traced, "order-empty", orderInsert("order_empty", "plain_rows"))
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			orderCommitPath(t, trace.statements(), orderInsert("order_empty", "plain_rows"), "commit")
			orderIdentities(t, db, "order-empty", 1)
		})

		t.Run("multiple live groups", func(t *testing.T) {
			db, traced, trace := orderStore(t)
			orderFeatureGroup(t, db, "order_multi_b", "rows_b", "a_group", "")
			orderFeatureGroup(t, db, "order_multi_a", "rows_a", "z_group", "")
			last := orderInsert("order_multi_a", "rows_a")
			tx := orderOpen(t, ctx, traced, "order-multi", orderInsert("order_multi_b", "rows_b"), last)
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			orderCommitPath(t, trace.statements(), last, "commit", orderFlush([2]string{"order_multi_a", "z_group"}, [2]string{"order_multi_b", "a_group"}))
			orderFiredBeforeTheSeal(t, db, "order_multi_a.z_group", "order_multi_b.a_group")
			orderIdentities(t, db, "order-multi", 1)
		})

		t.Run("removed group beside a live group", func(t *testing.T) {
			db, traced, trace := orderStore(t)
			orderFeatureGroup(t, db, "order_removed", "live_rows", "live_group", "")
			orderFeatureGroup(t, db, "order_removed", "gone_rows", "gone_group", "")
			orderExec(t, db, "drop trigger gone_group on order_removed.gone_rows")
			last := orderInsert("order_removed", "gone_rows")
			tx := orderOpen(t, ctx, traced, "order-removed", orderInsert("order_removed", "live_rows"), last)
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			orderCommitPath(t, trace.statements(), last, "commit", orderFlush([2]string{"order_removed", "live_group"}))
			orderFiredBeforeTheSeal(t, db, "order_removed.live_group")
		})

		t.Run("quoted names and one name in two schemas", func(t *testing.T) {
			db, traced, trace := orderStore(t)
			orderFeatureGroup(t, db, "Order Mixed", "Mixed Rows", "Group.One", "")
			orderFeatureGroup(t, db, "order_twin_a", "twin_rows", "twin_group", "")
			orderFeatureGroup(t, db, "order_twin_b", "twin_rows", "twin_group", "")
			last := orderInsert("order_twin_a", "twin_rows")
			tx := orderOpen(t, ctx, traced, "order-quoted", orderInsert("Order Mixed", "Mixed Rows"), last)
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			// Written out rather than built, so the quoting is the statement's own, and order_twin_b's
			// group of the same name, whose table the transaction never wrote, is not named.
			orderCommitPath(t, trace.statements(), last, "commit", `set constraints "Order Mixed"."Group.One", "order_twin_a"."twin_group" immediate`)
			orderFiredBeforeTheSeal(t, db, "Order Mixed.Group.One", "order_twin_a.twin_group")
		})

		t.Run("a relation the transaction does not lock", func(t *testing.T) {
			db, traced, trace := orderStore(t)
			orderFeatureGroup(t, db, "order_unlocked", "touched_rows", "touched_group", "")
			orderFeatureGroup(t, db, "order_unlocked", "untouched_rows", "untouched_group", "")
			last := orderInsert("order_unlocked", "touched_rows")
			tx := orderOpen(t, ctx, traced, "order-unlocked", last)
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			orderCommitPath(t, trace.statements(), last, "commit", orderFlush([2]string{"order_unlocked", "touched_group"}))
			orderFiredBeforeTheSeal(t, db, "order_unlocked.touched_group")
		})

		t.Run("same name as the close in another schema", func(t *testing.T) {
			db, traced, trace := orderStore(t)
			orderFeatureGroup(t, db, "order_close", "close_rows", "graph_transactions_close", "")
			last := orderInsert("order_close", "close_rows")
			tx := orderOpen(t, ctx, traced, "order-close", last)
			if err := tx.Commit(ctx); err != nil {
				if errors.Is(err, store.ErrGraphClosedEarly) {
					t.Fatalf("the flush fired the public graph close before the seal: %v", err)
				}
				t.Fatal(err)
			}
			orderCommitPath(t, trace.statements(), last, "commit", orderFlush([2]string{"order_close", "graph_transactions_close"}))
			orderFiredBeforeTheSeal(t, db, "order_close.graph_transactions_close")
			orderIdentities(t, db, "order-close", 1)
		})

		t.Run("BeforeCommit work", func(t *testing.T) {
			db, traced, trace := orderStore(t)
			orderFeatureGroup(t, db, "order_before", "step_rows", "step_group", "")
			step := orderInsert("order_before", "step_rows")
			stepCtx := store.WithBeforeCommit(ctx, func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, step)
				return err
			})
			tx := orderOpen(t, stepCtx, traced, "order-before")
			if err := tx.Commit(stepCtx); err != nil {
				t.Fatal(err)
			}
			orderCommitPath(t, trace.statements(), step, "commit", orderFlush([2]string{"order_before", "step_group"}))
			orderFiredBeforeTheSeal(t, db, "order_before.step_group")
			orderIdentities(t, db, "order-before", 1)
		})

		t.Run("prepare", func(t *testing.T) {
			db, traced, trace := orderStore(t)
			orderFeatureGroup(t, db, "order_prepare_b", "rows_b", "a_group", "")
			orderFeatureGroup(t, db, "order_prepare_a", "rows_a", "z_group", "")
			last := orderInsert("order_prepare_a", "rows_a")
			tx := orderOpen(t, ctx, traced, "order-prepare", orderInsert("order_prepare_b", "rows_b"), last)
			gid := fmt.Sprintf("graph-order-test-%d-%d", os.Getpid(), tx.Conn().PgConn().PID())
			err := store.PrepareTransaction(ctx, tx, gid)
			statements := trace.statements()
			if err == nil {
				// A prepared transaction outlives its connection and keeps its database from being
				// dropped, so it is resolved whatever this arm finds.
				t.Cleanup(func() { _, _ = db.Pool.Exec(context.Background(), "rollback prepared "+store.QuoteLiteral(gid)) })
			}
			orderCommitPath(t, statements, last, "prepare transaction "+store.QuoteLiteral(gid), orderFlush([2]string{"order_prepare_a", "z_group"}, [2]string{"order_prepare_b", "a_group"}))
			if err != nil {
				var pgErr *pgconn.PgError
				if !errors.As(err, &pgErr) || pgErr.Code != "55000" {
					t.Fatalf("prepare = %v; want success or PostgreSQL's disabled-prepare refusal", err)
				}
				return
			}
			// COMMIT PREPARED, so the log rows the flushed triggers wrote before PREPARE can be read.
			orderExec(t, db, "commit prepared "+store.QuoteLiteral(gid))
			orderFiredBeforeTheSeal(t, db, "order_prepare_a.z_group", "order_prepare_b.a_group")
			orderIdentities(t, db, "order-prepare", 1)
		})

		t.Run("cascade", func(t *testing.T) {
			db, traced, trace := orderStore(t)
			orderFeatureGroup(t, db, "order_cascade", "b_rows", "b_group", "")
			orderFeatureGroup(t, db, "order_cascade", "a_rows", "a_group", "insert into order_cascade.b_rows values (1);")
			last := orderInsert("order_cascade", "a_rows")
			tx := orderOpen(t, ctx, traced, "order-cascade", last)
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			orderCommitPath(t, trace.statements(), last, "commit",
				orderFlush([2]string{"order_cascade", "a_group"}), orderFlush([2]string{"order_cascade", "b_group"}))
			orderFiredBeforeTheSeal(t, db, "order_cascade.a_group", "order_cascade.b_group")
		})

		t.Run("failure publishes nothing", func(t *testing.T) {
			db, traced, trace := orderStore(t)
			orderFeatureGroup(t, db, "order_failure", "fail_rows", "fail_group", "raise exception 'order test refusal';")
			orderExec(t, db, "create table order_failure.kept_rows (id bigint)")
			tx := orderOpen(t, ctx, traced, "order-failure", orderInsert("order_failure", "kept_rows"), orderInsert("order_failure", "fail_rows"))
			err := tx.Commit(ctx)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Message != "order test refusal" || errors.Is(err, store.ErrGraphClosedEarly) {
				t.Fatalf("commit = %v; want the flushed trigger's own refusal", err)
			}
			statements := trace.statements()
			if !slices.Contains(statements, orderFlush([2]string{"order_failure", "fail_group"})) || slices.ContainsFunc(statements, isGraphSealStatement) || slices.Contains(statements, "commit") {
				t.Fatalf("a failed flush must stop the commit path before its seal and COMMIT: %q", statements)
			}
			for _, table := range []string{"order_failure.kept_rows", "order_failure.fail_rows", "order_log.fired"} {
				if rows := orderCount(t, db, "select count(*) from "+table); rows != 0 {
					t.Errorf("%s holds %d rows after the failed flush; want none", table, rows)
				}
			}
			orderIdentities(t, db, "order-failure", 0)
		})

		t.Run("pinned connection", func(t *testing.T) {
			db := orderDatabase(t)
			orderFeatureGroup(t, db, "order_pinned", "step_rows", "step_group", "")
			trace := new(orderTrace)
			config := db.Pool.Config().ConnConfig
			config.Tracer = trace
			conn, err := pgx.ConnectConfig(ctx, config)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = conn.Close(context.Background()) })
			step := orderInsert("order_pinned", "step_rows")
			stepCtx := store.WithBeforeCommit(ctx, func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, step)
				return err
			})
			tx, err := store.BeginOn(stepCtx, conn, pgx.TxOptions{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
			if err := store.EnableGraphTransaction(tx, store.ServiceGraphWriter("order-pinned")); err != nil {
				t.Fatal(err)
			}
			if err := orderBatch(stepCtx, tx, "order-pinned"); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(stepCtx); err != nil {
				t.Fatal(err)
			}
			orderCommitPath(t, trace.statements(), step, "commit", orderFlush([2]string{"order_pinned", "step_group"}))
			orderFiredBeforeTheSeal(t, db, "order_pinned.step_group")
			orderIdentities(t, db, "order-pinned", 1)
		})
	})

	t.Run("deferred-tail-before-position", func(t *testing.T) {
		db, traced, trace := orderStore(t)
		orderExec(t, db, "create schema order_tail", "create table order_tail.gate (id bigint primary key)", "insert into order_tail.gate values (1)")
		orderFeatureGroup(t, db, "order_tail", "tail_rows", "tail_group", "perform 1 from order_tail.gate where id = 1 for update;")
		orderFeatureGroup(t, db, "order_tail", "disjoint_rows", "disjoint_group", "")

		blocker, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = blocker.Rollback(context.Background()) })
		if _, err := blocker.Exec(ctx, "select 1 from order_tail.gate where id = 1 for update"); err != nil {
			t.Fatal(err)
		}
		blockerPID := blocker.Conn().PgConn().PID()

		last := orderInsert("order_tail", "tail_rows")
		t1 := orderOpen(t, ctx, traced, "order-tail", last)
		t1PID := t1.Conn().PgConn().PID()
		committed := make(chan error, 1)
		go func() { committed <- t1.Commit(ctx) }()

		// waitsOnTheBlocker reads whether T1's backend is queued behind the blocker's transaction.
		waitsOnTheBlocker := func() (bool, error) {
			var waiting bool
			err := db.Pool.QueryRow(ctx, `select exists (select from pg_catalog.pg_stat_activity
				where pid = $1 and `+lockwaittest.WaitingOn("transactionid")+` and $2::integer = any(pg_catalog.pg_blocking_pids(pid)))`,
				t1PID, blockerPID).Scan(&waiting)
			return waiting, err
		}
		var early error
		returned := false
		testwait.Until(t, "T1's backend to queue behind the blocker's row lock inside its flush, or T1's commit to return", func() (string, bool) {
			select {
			case early = <-committed:
				returned = true
				return "T1's commit returned", true
			default:
			}
			waiting, err := waitsOnTheBlocker()
			if err != nil {
				return err.Error(), false
			}
			return fmt.Sprintf("waiting=%t", waiting), waiting
		})
		if returned {
			t.Fatalf("T1's commit returned %v before it waited on the blocker's row lock", early)
		}
		tailFlush := orderFlush([2]string{"order_tail", "tail_group"})
		if statements := trace.statements(); !slices.Contains(statements, tailFlush) || slices.ContainsFunc(statements, isGraphSealStatement) {
			t.Fatalf("while T1 waits, its trace holds %q; want its flush of the tail and no seal", statements)
		}

		t2 := orderOpen(t, ctx, db, "order-tail-disjoint", orderInsert("order_tail", "disjoint_rows"))
		var disjoint error
		testwait.Returns(t, "the disjoint graph transaction to commit while T1 waits in its flush", func() { disjoint = t2.Commit(ctx) })
		if disjoint != nil {
			t.Fatalf("the disjoint graph transaction's commit = %v; want nil", disjoint)
		}
		if waiting, err := waitsOnTheBlocker(); err != nil || !waiting {
			t.Fatalf("T1 waits on the blocker after the disjoint commit: %t, %v; want it still waiting", waiting, err)
		}

		if err := blocker.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := testwait.Receive(t, "T1's commit to return once the blocker committed", committed); err != nil {
			t.Fatalf("T1's commit = %v; want nil", err)
		}
		orderCommitPath(t, trace.statements(), last, "commit", tailFlush)
		orderFiredBeforeTheSeal(t, db, "order_tail.disjoint_group", "order_tail.tail_group")
		if rows := orderCount(t, db, "select count(*) from order_tail.tail_rows"); rows != 1 {
			t.Fatalf("order_tail.tail_rows holds %d rows; want T1's one", rows)
		}
		orderIdentities(t, db, "order-tail", 1)
		orderIdentities(t, db, "order-tail-disjoint", 1)
	})
}

// isGraphSealStatement reports whether sql is the seal the store's commit path sends. It is the one
// place this file names the seal, as the store's seal census lists it.
func isGraphSealStatement(sql string) bool { return sql == "select public.graph_tx_seal()" }

// orderTrace records the SQL of every statement and every batched statement started on the
// connections it traces, in the order they started.
type orderTrace struct {
	mu  sync.Mutex
	sql []string
}

func (t *orderTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	t.mu.Lock()
	t.sql = append(t.sql, data.SQL)
	t.mu.Unlock()
	return ctx
}

func (*orderTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (t *orderTrace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	t.mu.Lock()
	for _, query := range data.Batch.QueuedQueries {
		t.sql = append(t.sql, query.SQL)
	}
	t.mu.Unlock()
	return ctx
}

func (*orderTrace) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (*orderTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData)     {}

func (t *orderTrace) statements() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.sql)
}

// orderDatabase opens an arm's database and creates the log its feature-group triggers write.
func orderDatabase(t *testing.T) *store.Store {
	t.Helper()
	db := storetest.Open(t)
	orderExec(t, db, "create schema order_log", "create table order_log.fired (seq bigint generated always as identity, grp text not null, sealed text)")
	return db
}

// orderStore adds a traced store to the arm's database. Only transactions under test use its pool.
func orderStore(t *testing.T) (db, traced *store.Store, trace *orderTrace) {
	t.Helper()
	db = orderDatabase(t)
	trace = new(orderTrace)
	return db, storetest.TracedStore(t, db, trace), trace
}

// orderExec runs each statement on db's pool, outside any transaction of the arm's own.
func orderExec(t *testing.T, db *store.Store, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := db.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

// orderFeatureGroup creates a feature group: schema, where it is absent, its table, and on that
// table a deferrable, initially deferred constraint trigger named group, whose function runs
// before and then logs schema.group with the seal setting it reads (dispatch.graph_sealed), which
// is empty before the seal and the identity after it.
func orderFeatureGroup(t *testing.T, db *store.Store, schema, table, group, before string) {
	t.Helper()
	rows := pgx.Identifier{schema, table}.Sanitize()
	function := pgx.Identifier{schema, "fire " + group}.Sanitize()
	orderExec(t, db,
		"create schema if not exists "+pgx.Identifier{schema}.Sanitize(),
		"create table if not exists "+rows+" (id bigint)",
		"create function "+function+"() returns trigger language plpgsql as $$ begin "+before+
			" insert into order_log.fired (grp, sealed) values ("+store.QuoteLiteral(schema+"."+group)+
			", pg_catalog.current_setting('dispatch.graph_sealed', true)); return null; end $$",
		"create constraint trigger "+pgx.Identifier{group}.Sanitize()+" after insert on "+rows+
			" deferrable initially deferred for each row execute function "+function+"()",
	)
}

// orderInsert is the write of one row into schema.table.
func orderInsert(schema, table string) string {
	return "insert into " + pgx.Identifier{schema, table}.Sanitize() + " values (1)"
}

// orderFlush is the flush statement that names groups, each a schema and a constraint, in that
// order, each quoted as an identifier.
func orderFlush(groups ...[2]string) string {
	names := make([]string, len(groups))
	for index, group := range groups {
		names[index] = `"` + group[0] + `"."` + group[1] + `"`
	}
	return "set constraints " + strings.Join(names, ", ") + " immediate"
}

// orderOpen begins a transaction of db's pool under ctx, enables it for service, and opens it with
// one batch that registers the person node service names and queues writes.
func orderOpen(t *testing.T, ctx context.Context, db *store.Store, service string, writes ...string) pgx.Tx {
	t.Helper()
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if err := store.EnableGraphTransaction(tx, store.ServiceGraphWriter(service)); err != nil {
		t.Fatal(err)
	}
	if err := orderBatch(ctx, tx, service, writes...); err != nil {
		t.Fatal(err)
	}
	return tx
}

// orderBatch sends one write batch on tx that registers the person node named node and queues
// writes, or a select where there are none: the open of an enabled transaction's first graph batch.
func orderBatch(ctx context.Context, tx pgx.Tx, node string, writes ...string) error {
	batch := store.NewWriteBatch(ctx)
	batch.RegisterGraphNode("person", node)
	if len(writes) == 0 {
		writes = []string{"select 1"}
	}
	for _, write := range writes {
		batch.Queue("", write)
	}
	return batch.Send(ctx, tx)
}

// orderCommitPath fails t unless statements, one transaction's statements in the order they
// started, hold last, the transaction's last deferred work, then flushes and no other SET
// CONSTRAINTS, in that order, then one seal, immediately followed by end, the COMMIT or the
// PREPARE, as their last statement.
func orderCommitPath(t *testing.T, statements []string, last, end string, flushes ...string) {
	t.Helper()
	worked := slices.Index(statements, last)
	var sent []int
	for index, statement := range statements {
		if strings.HasPrefix(strings.ToLower(statement), "set constraints") {
			sent = append(sent, index)
		}
	}
	seal := slices.IndexFunc(statements, isGraphSealStatement)
	seals := 0
	for _, statement := range statements {
		if isGraphSealStatement(statement) {
			seals++
		}
	}
	ordered := worked >= 0 && seals == 1 && seal == len(statements)-2 && statements[len(statements)-1] == end && len(sent) == len(flushes)
	for index := 0; ordered && index < len(sent); index++ {
		ordered = statements[sent[index]] == flushes[index] && sent[index] > worked && sent[index] < seal
	}
	if !ordered || worked > seal {
		t.Fatalf("the transaction sent %q; want %q, then the flushes %q, then the seal, then %q last", statements, last, flushes, end)
	}
}

// orderFired is one row of an arm's log: the group whose trigger fired, and the seal setting it read
// then, empty before the seal.
type orderFired struct {
	Group, Sealed string
}

// orderFiredBeforeTheSeal fails t unless db's log holds groups, each once and in any order, each
// fired before the seal, and nothing else.
func orderFiredBeforeTheSeal(t *testing.T, db *store.Store, groups ...string) {
	t.Helper()
	rows, err := db.Pool.Query(context.Background(), `select grp, coalesce(sealed, '') from order_log.fired order by grp collate "C"`)
	if err != nil {
		t.Fatal(err)
	}
	fired, err := pgx.CollectRows(rows, pgx.RowToStructByPos[orderFired])
	if err != nil {
		t.Fatal(err)
	}
	want := make([]orderFired, len(groups))
	for index, group := range groups {
		want[index] = orderFired{Group: group}
	}
	slices.SortFunc(want, func(a, b orderFired) int { return strings.Compare(a.Group, b.Group) })
	if !slices.Equal(fired, want) {
		t.Fatalf("the feature groups fired %+v; want %q, each before the seal (an empty seal setting)", fired, groups)
	}
}

// orderIdentities fails t unless db holds want graph_transactions rows of service.
func orderIdentities(t *testing.T, db *store.Store, service string, want int64) {
	t.Helper()
	if got := orderCount(t, db, "select count(*) from graph_transactions where service = "+store.QuoteLiteral(service)); got != want {
		t.Fatalf("graph_transactions holds %d rows of %s; want %d", got, service, want)
	}
}

// orderCount is the count query answers on db's pool.
func orderCount(t *testing.T, db *store.Store, query string) int64 {
	t.Helper()
	var count int64
	if err := db.Pool.QueryRow(context.Background(), query).Scan(&count); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return count
}
