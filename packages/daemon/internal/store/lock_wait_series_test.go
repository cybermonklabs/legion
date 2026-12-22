package store

import (
	"bufio"
	"context"
	"errors"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/metrics/metricstest"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const pauseHolderSQL = "select pg_advisory_xact_lock(hashtext('legion.pause.issue'), hashtext('LEGION-1'))"

func testPauseLockRecordsWaitAndHold(t *testing.T) {
	testRegistryXactLock(t, "pause_issue", pauseHolderSQL, func(ctx context.Context, tx pgx.Tx) error {
		return LockIssueForPause(ctx, tx, "LEGION-1")
	})
}

func testLeaderLockRecordsWaitAndHold(t *testing.T) {
	// The typed registry entry and both epoch routes use this SQL key.
	testRegistryXactLock(t, "leader", "select pg_advisory_xact_lock(1208002, hashtext('LEGION'))", func(ctx context.Context, tx pgx.Tx) error {
		return pg.TakeLock(ctx, tx, pg.KeyLeader, "LEGION")
	})
}

func testLeaderOpeningRecordsWaitAndHold(t *testing.T) {
	for _, rollback := range []bool{false, true} {
		name := "commit"
		if rollback {
			name = "rollback"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			dsn := migratedStoreTemplate.Clone(t, "legion_leader_opening")
			st := openObservedStore(t, dsn, nil)
			obs := metricstest.NewLockObserver(testProject, "leader")
			gated, err := OpenGated(ctx, dsn, pg.Gate{Project: "LEGION"}, nil, pg.WithLockObserver(obs))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(gated.Close)
			if _, err := gated.PG().TakeEpoch(ctx); err != nil {
				t.Fatal(err)
			}
			// The initial epoch take has already ended; count opening after it.
			obs.AssertCounts(t, 1, 1)
			holder := startLockBlocker(t, ctx, st.Pool(), "select pg_advisory_xact_lock(1208002, hashtext('LEGION'))")
			entered := make(chan int32, 1)
			finish := make(chan struct{})
			done := make(chan error, 1)
			go func() {
				done <- Transact(ctx, gated.Pool(), func(ctx context.Context, tx pgx.Tx) error {
					entered <- backendPID(tx)
					select {
					case <-finish:
					case <-ctx.Done():
						return ctx.Err()
					}
					if rollback {
						return errLockSeriesRollback
					}
					return nil
				})
			}()
			waiter := advisoryWaiter(t, ctx, st.Pool(), backendPID(holder), "ShareLock")
			heldWait := obs.AssertBlockedGrowth(t, lockSeriesDelay, func() bool {
				return lockSeriesBlocked(t, ctx, st.Pool(), waiter, backendPID(holder))
			}, 1, 1)
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if pid := lockWaiterPID(t, ctx, entered, done); pid != waiter {
				t.Fatalf("write entered on backend %d; blocked opening was backend %d", pid, waiter)
			}
			if open := obs.AssertCounts(t, 2, 1); open.Wait < heldWait.Wait {
				t.Fatalf("opening leader wait shrank: blocked=%g open=%g", heldWait.Wait, open.Wait)
			}
			close(finish)
			err = <-done
			if (!rollback && err != nil) || (rollback && !errors.Is(err, errLockSeriesRollback)) {
				t.Fatalf("write: %v, rollback=%t", err, rollback)
			}
			obs.AssertCounts(t, 2, 2)
		})
	}
}

func testTakeEpochRecordsWaitAndHold(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	dsn := migratedStoreTemplate.Clone(t, "legion_leader_epoch")
	st := openObservedStore(t, dsn, nil)
	if _, err := st.Pool().Exec(ctx, "insert into leader (project, epoch) values ('LEGION', 1)"); err != nil {
		t.Fatal(err)
	}
	obs := metricstest.NewLockObserver(testProject, "leader")
	gated, err := OpenGated(ctx, dsn, pg.Gate{Project: "LEGION"}, nil, pg.WithLockObserver(obs))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(gated.Close)
	holder := startLockBlocker(t, ctx, st.Pool(), "select pg_advisory_xact_lock_shared(1208002, hashtext('LEGION'))")
	row := startLockBlocker(t, ctx, st.Pool(), "select epoch from leader where project = 'LEGION' for update")
	type result struct {
		epoch pg.Epoch
		err   error
	}
	done := make(chan result, 1)
	go func() {
		epoch, err := gated.PG().TakeEpoch(ctx)
		done <- result{epoch, err}
	}()
	waiter := advisoryWaiter(t, ctx, st.Pool(), backendPID(holder), "ExclusiveLock")
	heldWait := obs.AssertBlockedGrowth(t, lockSeriesDelay, func() bool {
		return lockSeriesBlocked(t, ctx, st.Pool(), waiter, backendPID(holder))
	}, 0, 0)
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	waitForLockSeries(t, ctx, st.Pool(), waiter, backendPID(row))
	if open := obs.AssertCounts(t, 1, 0); open.Wait < heldWait.Wait {
		t.Fatalf("standalone leader wait shrank: blocked=%g open=%g", heldWait.Wait, open.Wait)
	}
	if err := row.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	got := <-done
	if got.err != nil || got.epoch != (pg.Epoch{Project: "LEGION", Epoch: 2, Previous: 1}) {
		t.Fatalf("epoch take = %+v, %v; want LEGION epoch 2 after 1", got.epoch, got.err)
	}
	obs.AssertCounts(t, 1, 1)
}

func testRegistryXactLock(t *testing.T, label, holderSQL string, take func(context.Context, pgx.Tx) error) {
	t.Helper()
	for _, rollback := range []bool{false, true} {
		name := "commit"
		if rollback {
			name = "rollback"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			obs := metricstest.NewLockObserver(testProject, label)
			st := openObservedStore(t, emptyDatabase(t), obs)
			holder := startLockBlocker(t, ctx, st.Pool(), holderSQL)
			pid := make(chan int32, 1)
			entered := make(chan struct{})
			finish := make(chan struct{})
			done := make(chan error, 1)
			go func() {
				done <- Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
					pid <- backendPID(tx)
					if err := take(ctx, tx); err != nil {
						return err
					}
					close(entered)
					select {
					case <-finish:
					case <-ctx.Done():
						return ctx.Err()
					}
					if rollback {
						return errLockSeriesRollback
					}
					return nil
				})
			}()
			backend := lockWaiterPID(t, ctx, pid, done)
			waitForLockSeries(t, ctx, st.Pool(), backend, backendPID(holder))
			heldWait := obs.AssertBlockedGrowth(t, lockSeriesDelay, func() bool {
				return lockSeriesBlocked(t, ctx, st.Pool(), backend, backendPID(holder))
			}, 0, 0)
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			select {
			case <-entered:
			case err := <-done:
				t.Fatalf("%s take: %v", label, err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if open := obs.AssertCounts(t, 1, 0); open.Wait < heldWait.Wait {
				t.Fatalf("%s wait shrank: blocked=%g open=%g", label, heldWait.Wait, open.Wait)
			}
			close(finish)
			err := <-done
			if (!rollback && err != nil) || (rollback && !errors.Is(err, errLockSeriesRollback)) {
				t.Fatalf("transaction: %v, rollback=%t", err, rollback)
			}
			obs.AssertCounts(t, 1, 1)
		})
	}
}

func backendPID(tx pgx.Tx) int32 { return int32(tx.Conn().PgConn().PID()) }

func startLockBlocker(t *testing.T, ctx context.Context, p *Pool, sql string) pgx.Tx {
	t.Helper()
	tx, err := p.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := testwait.TeardownContext(t)
		defer cancel()
		_ = tx.Rollback(cleanup)
	})
	if _, err := tx.Exec(ctx, sql); err != nil {
		t.Fatal(err)
	}
	return tx
}

func lockWaiterPID(t *testing.T, ctx context.Context, pid <-chan int32, done <-chan error) int32 {
	t.Helper()
	select {
	case backend := <-pid:
		return backend
	case err := <-done:
		t.Fatalf("operation returned before sending its PostgreSQL backend PID: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	return 0
}

func waitForLockSeries(t *testing.T, ctx context.Context, p *Pool, waiter, holder int32) {
	t.Helper()
	testwait.WithinPolling(t, 4*time.Second, testwait.Poll, "PostgreSQL waiter blocked by the lock holder", func() bool {
		return lockSeriesBlocked(t, ctx, p, waiter, holder)
	})
}

func lockSeriesBlocked(t *testing.T, ctx context.Context, p *Pool, waiter, holder int32) bool {
	t.Helper()
	var waiting bool
	if err := p.QueryRow(ctx, "select $1::int = any(pg_blocking_pids($2))", holder, waiter).Scan(&waiting); err != nil {
		t.Fatal(err)
	}
	return waiting
}

// advisoryWaiter observes a blocked opening (which has not returned a tx)
// without depending on how the implementation spells its lock SQL.
func advisoryWaiter(t *testing.T, ctx context.Context, p *Pool, holder int32, mode string) int32 {
	t.Helper()
	var pid int32
	testwait.WithinPolling(t, 4*time.Second, testwait.Poll, "a backend waiting on the holder's advisory key", func() bool {
		if err := p.QueryRow(ctx, `select coalesce(min(waiter.pid), 0)
			from pg_locks waiter join pg_locks held using (locktype, database, classid, objid, objsubid)
			where held.pid = $1 and held.locktype = 'advisory' and held.granted
			and not waiter.granted and waiter.mode = $2 and $1 = any(pg_blocking_pids(waiter.pid))`, holder, mode).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		return pid != 0
	})
	return pid
}

func testMigrationLockRecordsWaitAndHold(t *testing.T, rollback bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	obs := metricstest.NewLockObserver(testProject, "migrate")
	st := openObservedStore(t, emptyDatabase(t), obs)
	// A separate test key pauses the migration after it took the real lock.
	holder := startLockBlocker(t, ctx, st.Pool(), "select pg_advisory_xact_lock(1208001)")
	const gateSQL = "select pg_advisory_xact_lock(1208999)"
	gate := startLockBlocker(t, ctx, st.Pool(), gateSQL)
	all, err := migrations.All()
	if err != nil || len(all) == 0 {
		t.Fatalf("migrations: %v, %d", err, len(all))
	}
	migration := all[0]
	migration.SQL = gateSQL + ";\n" + migration.SQL
	if rollback {
		migration.SQL += "\n; select 1 / 0"
	}
	type result struct {
		applied int
		err     error
	}
	done := make(chan result, 1)
	go func() {
		applied, err := st.PG().Migrate(ctx, []migrations.Migration{migration})
		done <- result{applied, err}
	}()
	backend := advisoryWaiter(t, ctx, st.Pool(), backendPID(holder), "ExclusiveLock")
	heldWait := obs.AssertBlockedGrowth(t, lockSeriesDelay, func() bool {
		return lockSeriesBlocked(t, ctx, st.Pool(), backend, backendPID(holder))
	}, 0, 0)
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	waitForLockSeries(t, ctx, st.Pool(), backend, backendPID(gate))
	if open := obs.AssertCounts(t, 1, 0); open.Wait < heldWait.Wait {
		t.Fatalf("migration wait shrank: blocked=%g open=%g", heldWait.Wait, open.Wait)
	}
	if err := gate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	got := <-done
	if rollback {
		var division *pgconn.PgError
		if got.applied != 0 || !errors.As(got.err, &division) || division.Code != "22012" {
			t.Fatalf("invalid migration: applied=%d, %v; want no migration and division by zero", got.applied, got.err)
		}
	} else if got.applied != 1 || got.err != nil {
		t.Fatalf("migration: applied=%d, %v; want one migration and no error", got.applied, got.err)
	}
	obs.AssertCounts(t, 1, 1)
}

func lockMetricFor(t *testing.T, reg *metrics.Registry, family, label string) float64 {
	t.Helper()
	w := httptest.NewRecorder()
	reg.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	prefix := family + `{lock="` + label + `",project="TEST"} `
	scan := bufio.NewScanner(strings.NewReader(w.Body.String()))
	for scan.Scan() {
		if value, ok := strings.CutPrefix(scan.Text(), prefix); ok {
			n, err := strconv.ParseFloat(value, 64)
			if err != nil {
				t.Fatalf("parse %s: %v", family, err)
			}
			return n
		}
	}
	if err := scan.Err(); err != nil {
		t.Fatal(err)
	}
	t.Fatalf("missing %s sample for %s", family, label)
	return 0
}

func TestBlockedLockIsSampledWithoutDoubleCounting(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	reg := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	st := openObservedStore(t, emptyDatabase(t), reg.LockObserver())
	holder := startLockBlocker(t, ctx, st.Pool(), pauseHolderSQL)
	pid := make(chan int32, 1)
	done := make(chan error, 1)
	start := time.Now()
	go func() {
		done <- Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			pid <- backendPID(tx)
			return LockIssueForPause(ctx, tx, "LEGION-1")
		})
	}()
	waitForLockSeries(t, ctx, st.Pool(), lockWaiterPID(t, ctx, pid, done), backendPID(holder))
	time.Sleep(lockSeriesDelay)
	reg.SampleLockWaits()
	first := lockMetricFor(t, reg, "legion_lock_wait_seconds_total", "pause_issue")
	if first < lockSeriesDelay.Seconds() {
		t.Fatalf("sample while blocked = %g, want at least %s", first, lockSeriesDelay)
	}
	if takes := lockMetricFor(t, reg, "legion_lock_takes_total", "pause_issue"); takes != 0 {
		t.Fatalf("blocked lock takes = %g, want 0", takes)
	}
	time.Sleep(100 * time.Millisecond)
	reg.SampleLockWaits()
	second := lockMetricFor(t, reg, "legion_lock_wait_seconds_total", "pause_issue")
	if second <= first {
		t.Fatalf("second sample %g did not grow from %g", second, first)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	wall := time.Since(start).Seconds()
	reg.SampleLockWaits()
	final := lockMetricFor(t, reg, "legion_lock_wait_seconds_total", "pause_issue")
	if final < second || final > wall+0.05 {
		t.Fatalf("final wait %g, second sample %g, enclosing wall %g", final, second, wall)
	}
	if takes := lockMetricFor(t, reg, "legion_lock_takes_total", "pause_issue"); takes != 1 {
		t.Fatalf("completed lock takes = %g, want 1", takes)
	}
}

func TestCancelledBlockedLockAccountsItsWait(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	reg := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	st := openObservedStore(t, emptyDatabase(t), reg.LockObserver())
	holder := startLockBlocker(t, ctx, st.Pool(), pauseHolderSQL)
	waiting, stop := context.WithCancel(ctx)
	defer stop()
	pid := make(chan int32, 1)
	done := make(chan error, 1)
	start := time.Now()
	go func() {
		done <- Transact(waiting, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			pid <- backendPID(tx)
			return LockIssueForPause(ctx, tx, "LEGION-1")
		})
	}()
	waitForLockSeries(t, ctx, st.Pool(), lockWaiterPID(t, ctx, pid, done), backendPID(holder))
	time.Sleep(lockSeriesDelay)
	stop()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("blocked acquisition after cancellation: %v", err)
	}
	elapsed := time.Since(start).Seconds()
	wait := lockMetricFor(t, reg, "legion_lock_wait_seconds_total", "pause_issue")
	if wait < lockSeriesDelay.Seconds() || wait > elapsed {
		t.Fatalf("cancelled wait = %g seconds, enclosing elapsed = %g", wait, elapsed)
	}
	if takes := lockMetricFor(t, reg, "legion_lock_takes_total", "pause_issue"); takes != 0 {
		t.Fatalf("cancelled lock takes = %g, want 0", takes)
	}
}

func TestCancelledFactGateAccountsItsWait(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	reg := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	st := openObservedStore(t, emptyDatabase(t), reg.LockObserver())
	release, err := st.Pool().FactGate(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	before := lockMetricFor(t, reg, "legion_lock_wait_seconds_total", "fact_turn")
	waiting, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	start := time.Now()
	go func() {
		release, err := st.Pool().FactGate(waiting, false)
		if err == nil {
			release()
		}
		done <- err
	}()
	testwait.WithinPolling(t, 3*time.Second, testwait.Poll, "one fact gate waiter", func() bool {
		return st.Pool().FactGateWaiting() == 1
	})
	time.Sleep(lockSeriesDelay)
	stop()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("blocked gate after cancellation: %v", err)
	}
	elapsed := time.Since(start).Seconds()
	wait := lockMetricFor(t, reg, "legion_lock_wait_seconds_total", "fact_turn") - before
	if wait < lockSeriesDelay.Seconds() || wait > elapsed {
		t.Fatalf("cancelled wait = %g seconds, enclosing elapsed = %g", wait, elapsed)
	}
	if takes := lockMetricFor(t, reg, "legion_lock_takes_total", "fact_turn"); takes != 1 {
		t.Fatalf("fact gate takes = %g, want only the holder's take", takes)
	}
}

type countingMetricObserver struct {
	*metrics.Registry
	holds atomic.Int64
}

func (o *countingMetricObserver) LockHeld(label string, held time.Duration) {
	if label == "catch_up" {
		o.holds.Add(1)
	}
	o.Registry.LockHeld(label, held)
}

func TestDelayedReentrantTakeKeepsOnlySampledWait(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	reg := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	observer := &countingMetricObserver{Registry: reg}
	st := openObservedStore(t, migratedStoreTemplate.Clone(t, "legion_lock_series"), observer)
	var id int64
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		row, err := record.NewOutboxRow("LEGION-208", record.Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: "tree", CatchUp: &record.CatchUp{Generation: 1, Launch: 1}}, time.Now())
		if err != nil {
			return err
		}
		id, err = record.NewStore().EnqueueID(ctx, tx, row)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// The per-row SELECT must read outbox, so a relation lock delays it even
	// though its advisory key is already held by this same transaction.
	holder := startLockBlocker(t, ctx, st.Pool(), "lock table outbox in access exclusive mode")
	pid := make(chan int32, 1)
	done := make(chan error, 1)
	go func() {
		done <- Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			if err := record.LockCatchUps(ctx, tx, "LEGION-208"); err != nil {
				return err
			}
			pid <- backendPID(tx)
			return pg.TakeLockEach(ctx, tx, pg.KeyOutboxCatchUp, id, string(record.OutboxKindNotice))
		})
	}()
	waitForLockSeries(t, ctx, st.Pool(), lockWaiterPID(t, ctx, pid, done), backendPID(holder))
	before := lockMetricFor(t, reg, "legion_lock_wait_seconds_total", "catch_up")
	time.Sleep(lockSeriesDelay)
	reg.SampleLockWaits()
	sampled := lockMetricFor(t, reg, "legion_lock_wait_seconds_total", "catch_up")
	if sampled-before < lockSeriesDelay.Seconds()-0.01 {
		t.Fatalf("sampled reentrant latency %g, want at least %s", sampled-before, lockSeriesDelay)
	}
	time.Sleep(100 * time.Millisecond)
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	reg.SampleLockWaits()
	if final := lockMetricFor(t, reg, "legion_lock_wait_seconds_total", "catch_up"); final != sampled {
		t.Fatalf("unsampled reentrant remainder was counted: sampled=%g final=%g", sampled, final)
	}
	if takes := lockMetricFor(t, reg, "legion_lock_takes_total", "catch_up"); takes != 1 {
		t.Fatalf("reentrant lock takes = %g, want 1", takes)
	}
	if holds := observer.holds.Load(); holds != 1 {
		t.Fatalf("reentrant lock holds = %d, want 1", holds)
	}
}
