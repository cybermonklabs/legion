package textversions

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/dispatch/internal/duty"
	"github.com/cybermonklabs/legion/dispatch/internal/events"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/dispatch/internal/textversions/textversionstest"
	"github.com/cybermonklabs/legion/internal/testkit/explaintest"
	"github.com/cybermonklabs/legion/internal/testkit/logtest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

func TestTheLoadSignalCountsOtherTransactions(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	reader, readerPassword := createLoginRole(t, database, "signal_reader", "")
	writer, writerPassword := createLoginRole(t, database, "signal_writer", "")
	asReader := storeAs(t, database, reader, readerPassword)
	asWriter := storeAs(t, database, writer, writerPassword)

	observer, err := asReader.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(observer.Release)
	assertSignal := func(want int, when string) {
		t.Helper()
		last := -1
		testwait.Eventually(t, fmt.Sprintf("the load signal %s to equal %d", when, want), func() bool {
			got, _, err := ReadLoadSignal(ctx, observer)
			if err != nil {
				t.Fatalf("load signal %s: %v", when, err)
			}
			if got != last {
				t.Logf("load signal %s = %d", when, got)
				last = got
			}
			return got == want
		})
	}

	idle, err := asReader.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(idle.Release)
	other, err := pgx.Connect(ctx, storetest.Empty(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close(context.Background()) })
	holdSignalTransaction(t, other)
	assertSignal(0, "with an idle connection, the reader, and a transaction in another database")

	idleInTransaction := holdSignalTransaction(t, idle)
	assertSignal(1, "with a connection idle in a transaction")

	if _, err := database.Pool.Exec(ctx, `create table fill_signal_work as select i from generate_series(1, 10000) i`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `grant select on fill_signal_work to `+reader); err != nil {
		t.Fatal(err)
	}
	active, err := asReader.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(active.Release)
	for _, stmt := range []string{
		`set min_parallel_table_scan_size = 0`,
		`set parallel_setup_cost = 0`,
		`set parallel_tuple_cost = 0`,
		`set max_parallel_workers_per_gather = 1`,
	} {
		if _, err := active.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	pid := active.Conn().PgConn().PID()
	stopParallel := startSignalStatement(t, active, `select sum(length(pg_sleep(1)::text)) from fill_signal_work`)
	testwait.Eventually(t, "a parallel worker of the active client to hold a virtual transaction ID lock", func() bool {
		var locked bool
		if err := observer.QueryRow(ctx, `
			select exists (
			  select from pg_stat_activity a join pg_locks l using (pid)
			   where a.leader_pid = $1 and a.datname = current_database()
			     and a.backend_type = 'parallel worker' and l.locktype = 'virtualxid' and l.granted
			)`, pid).Scan(&locked); err != nil {
			t.Fatal(err)
		}
		return locked
	})
	assertSignal(2, "with one statement running and one connection idle in a transaction, excluding the parallel worker")
	stopParallel()
	holdsTransaction := func(pid uint32) bool {
		var locked bool
		if err := observer.QueryRow(ctx, `
			select exists (select from pg_locks where pid = $1 and locktype = 'virtualxid' and granted)
		`, pid).Scan(&locked); err != nil {
			t.Fatal(err)
		}
		return locked
	}
	testwait.Eventually(t, "the canceled parallel query's transaction to end on the server", func() bool {
		return !holdsTransaction(pid)
	})

	foreign, err := asWriter.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(foreign.Release)
	holdSignalTransaction(t, foreign)
	var hidden bool
	if err := observer.QueryRow(ctx, `
		select not pg_has_role(current_user, 'pg_read_all_stats', 'USAGE')
		       and backend_type is null and usesysid is not null
		  from pg_stat_activity where pid = $1`, foreign.Conn().PgConn().PID()).Scan(&hidden); err != nil || !hidden {
		t.Fatalf("the reader must see the writer's login but not its backend type: hidden = %t, error = %v", hidden, err)
	}
	assertSignal(2, "with another login idle in a transaction, as seen without pg_read_all_stats")

	foreignActive, err := asWriter.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(foreignActive.Release)
	foreignPID := foreignActive.Conn().PgConn().PID()
	startSignalStatement(t, foreignActive, `select pg_sleep(3600)`)
	testwait.Eventually(t, "the other login's running statement to hold a virtual transaction ID lock", func() bool {
		return holdsTransaction(foreignPID)
	})
	assertSignal(3, "with another login's running statement and idle transaction")
	if err := idleInTransaction.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	assertSignal(2, "after the same-login idle transaction ends")

	graphBuildsKey := func(tx pgx.Tx) (bool, error) {
		_, err := tx.Exec(ctx, `select pg_advisory_xact_lock_shared($1)`, store.MeaningGraphBuildsKey)
		return err == nil, err
	}
	for _, session := range []struct {
		what, application string
		lock              func(pgx.Tx) (bool, error)
	}{
		{"a meaning graph build", store.IndexBuildApplication, graphBuildsKey},
		{"a meaning graph build of an earlier release", store.EarlierGraphBuildApplication, graphBuildsKey},
		{"a step of the search index compaction", store.SearchIndexStepApplicationName, func(tx pgx.Tx) (bool, error) {
			return duty.TryTransactionLease(ctx, tx, "search-index-compaction")
		}},
		{"a write-out of the search indexes", store.SearchIndexWriteOutApplicationName, func(tx pgx.Tx) (bool, error) {
			return duty.TryTransactionLease(ctx, tx, "search-index-write-out")
		}},
	} {
		tx := holdSignalTransaction(t, idle)
		name := func(application string) {
			t.Helper()
			if _, err := tx.Exec(ctx, `select set_config('application_name', $1, true)`, application); err != nil {
				t.Fatal(err)
			}
		}
		name(session.application)
		assertSignal(3, "with a transaction that has the name of "+session.what+" and not its lock")
		if took, err := session.lock(tx); err != nil || !took {
			t.Fatalf("take the lock of %s: %t, %v", session.what, took, err)
		}
		assertSignal(2, "with "+session.what)
		name("another client")
		assertSignal(3, "with a transaction that has the lock of "+session.what+" and not its name")
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		assertSignal(2, "after the transaction with the lock of "+session.what+" ends")
	}
}

func TestTheReadsOfOpenTransactionsReadTheLockListOnceForAllConnections(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	const open = 16
	for range open {
		conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close(context.Background()) })
		holdSignalTransaction(t, conn)
	}
	sent := &explaintest.RecordedTx{Tx: holdSignalTransaction(t, database.Pool)}
	if _, _, err := ReadLoadSignal(ctx, sent); err != nil {
		t.Fatal(err)
	}
	if _, err := store.OpenWriters(ctx, sent, ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.ComputeTextVersionsReach(ctx, sent, 0, 0); err != nil {
		t.Fatal(err)
	}
	var reads []explaintest.Statement
	for _, statement := range sent.Sent {
		if strings.Contains(statement.SQL, "pg_stat_activity") {
			reads = append(reads, statement)
		}
	}
	names := []string{"the load signal", "search upkeep's read of the open writers", "the keyword table's reach"}
	if len(reads) != len(names) {
		t.Fatalf("%d statements read the sessions, want one for each of %q", len(reads), names)
	}
	for i, plan := range explaintest.ExplainEach(t, ctx, database.Pool, reads, "force_custom_plan") {
		var scans float64
		for _, node := range explaintest.Nodes(t, plan) {
			if node.FunctionName == "pg_lock_status" {
				scans += node.Loops
			}
		}
		if scans == 0 || scans > open {
			t.Errorf("beside %d open transactions %s reads the lock list %.0f times, want once, and once more for each session on the server that has the name of a build or a step:\n%s", open, names[i], scans, explaintest.Outline(t, plan))
		}
	}
}

func startSignalStatement(t *testing.T, conn *pgxpool.Conn, stmt string) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := conn.Exec(ctx, stmt)
		done <- err
	}()
	stop := sync.OnceFunc(func() {
		cancel()
		if err := testwait.Receive(t, "the running statement to return on cancellation", done); !errors.Is(err, context.Canceled) {
			t.Errorf("the running statement returned %v; want context.Canceled", err)
		}
	})
	t.Cleanup(stop)
	return stop
}

type signalTxBeginner interface {
	Begin(context.Context) (pgx.Tx, error)
}

func holdSignalTransaction(t *testing.T, conn signalTxBeginner) pgx.Tx {
	t.Helper()
	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := tx.Rollback(context.Background()); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			t.Errorf("roll back load transaction: %v", err)
		}
	})
	return tx
}

func TestTheFillPausesOnAnotherProcesssLoad(t *testing.T) {
	t.Parallel()
	const bound = 2
	for _, oldSignal := range []bool{false, true} {
		name := "database load pauses the fill"
		if oldSignal {
			name = "control: local pool wait misses the load"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			database := storetest.Open(t)
			textversionstest.SeedIssue(t, database)
			event := commitComment(t, database, events.NewBroker(), textversionstest.Issue)
			fillDB := storetest.SecondProcess(t, database)
			other, err := pgxpool.NewWithConfig(ctx, database.Pool.Config())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(other.Close)
			var load [bound + 1]pgx.Tx
			for i := range load {
				load[i] = holdSignalTransaction(t, other)
			}

			readHigh := make(chan struct{}, 2)
			readLow := make(chan struct{}, 1)
			pauses := &logtest.Buffer{}
			awaitPauseLine := func(line string) {
				t.Helper()
				testwait.Eventually(t, "the fill's pause to log "+line, func() bool { return strings.Contains(pauses.String(), line) })
			}
			fill := startFillWith(t, fillDB, nil, true, func(cfg *Config) {
				pauseOn := func(signal LoadSignal) func(context.Context) error {
					return NewPause(signal, bound, clock.Real(), slog.New(slog.NewJSONHandler(pauses, nil)), testPauseLines)
				}
				if oldSignal {
					cfg.Pause = pauseOn(&localWaitSignal{pool: fillDB.Pool, high: bound})
					return
				}
				read := NewLoadSignal(fillDB.Pool)
				cfg.Pause = pauseOn(loadSignalFunc(func(ctx context.Context) (int, error) {
					count, err := read.Read(ctx)
					if err == nil {
						switch {
						case count >= bound:
							select {
							case readHigh <- struct{}{}:
							default:
							}
						default:
							select {
							case readLow <- struct{}{}:
							default:
							}
						}
					}
					return count, err
				}))
			})
			if oldSignal {
				textversionstest.AwaitRows(t, database, []int64{event.id}, nil)
				if log := pauses.String(); log != "" {
					t.Fatalf("local pool wait paused the fill on another pool's load:\n%s", log)
				}
				return
			}

			awaitPauseLine(testPauseLines.Paused)
			for range 2 {
				testwait.Receive(t, "the fill to read database load above its bound", readHigh)
			}
			var tookBatch bool
			if err := database.Pool.QueryRow(ctx, `select exists (select from search_text_versions_fill)`).Scan(&tookBatch); err != nil || tookBatch {
				t.Fatalf("the fill took a batch while another pool held %d transactions: took batch = %t, error = %v\n%s", len(load), tookBatch, err, fill.Log())
			}
			for _, tx := range load {
				if err := tx.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
			}
			testwait.Receive(t, "the fill to read database load below its bound as the other pool's transactions end", readLow)
			awaitPauseLine(testPauseLines.Continues)
			textversionstest.AwaitRows(t, database, []int64{event.id}, nil)
		})
	}
}

type localWaitSignal struct {
	pool    interface{ Stat() *pgxpool.Stat }
	high    int
	samples []struct {
		at    time.Time
		total time.Duration
	}
}

func (s *localWaitSignal) Read(context.Context) (int, error) {
	now := time.Now()
	cutoff := now.Add(-10 * time.Second)
	for len(s.samples) > 0 && s.samples[0].at.Before(cutoff) {
		s.samples = s.samples[1:]
	}
	total := s.pool.Stat().EmptyAcquireWaitTime()
	s.samples = append(s.samples, struct {
		at    time.Time
		total time.Duration
	}{now, total})
	if total-s.samples[0].total >= 500*time.Millisecond {
		return s.high, nil
	}
	return 0, nil
}
