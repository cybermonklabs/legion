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
	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

type countingMetricObserver struct {
	*metrics.Registry
	holds atomic.Int64
}

func (o *countingMetricObserver) LockHeld(label string, held time.Duration) {
	o.holds.Add(1)
	o.Registry.LockHeld(label, held)
}

type lockPIDTracer struct{ pid chan int32 }

func (t *lockPIDTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == "select pg_advisory_xact_lock($1)" {
		t.pid <- int32(conn.PgConn().PID())
	}
	return ctx
}
func (*lockPIDTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func waitForLockSeries(t *testing.T, ctx context.Context, p *Pool, pid int32) {
	t.Helper()
	for {
		var waiting bool
		if err := p.QueryRow(ctx, "select exists(select 1 from pg_stat_activity where pid=$1 and "+lockwaittest.WaitingOn("advisory")+")", pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			return
		}
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func testPauseLockRecordsWaitAndHold(t *testing.T) {
	for _, rollback := range []bool{false, true} {
		name := "commit"
		if rollback {
			name = "rollback"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			st := emptyStore(t)
			holder, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(ctx) }()
			if _, err := holder.Exec(ctx, "select pg_advisory_xact_lock(hashtext('legion.pause.issue'), hashtext('LEGION-1'))"); err != nil {
				t.Fatal(err)
			}
			obs := &lockRecorder{}
			st.Pool().SetLockObserver(obs)
			pid := make(chan int32, 1)
			entered := make(chan struct{})
			finish := make(chan struct{})
			done := make(chan error, 1)
			go func() {
				done <- Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
					pid <- int32(tx.Conn().PgConn().PID())
					if err := LockIssueForPause(ctx, tx, "LEGION-1"); err != nil {
						return err
					}
					close(entered)
					select {
					case <-finish:
					case <-ctx.Done():
						return ctx.Err()
					}
					if rollback {
						return errors.New("rollback")
					}
					return nil
				})
			}()
			var backend int32
			select {
			case backend = <-pid:
			case err := <-done:
				t.Fatalf("begin: %v", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			waitForLockSeries(t, ctx, st.Pool(), backend)
			time.Sleep(300 * time.Millisecond)
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			select {
			case <-entered:
			case err := <-done:
				t.Fatalf("pause lock: %v", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if w, h := obs.counts(); w != 1 || h != 0 {
				t.Fatalf("open: waits=%d holds=%d", w, h)
			}
			close(finish)
			err = <-done
			if (err != nil) != rollback {
				t.Fatalf("transaction: %v", err)
			}
			if w, h := obs.counts(); w != 1 || h != 1 {
				t.Fatalf("ended: waits=%d holds=%d", w, h)
			}
			obs.mu.Lock()
			defer obs.mu.Unlock()
			if obs.waits[0].label != "pause_issue" || obs.waits[0].duration < 300*time.Millisecond {
				t.Fatalf("wait: %+v", obs.waits[0])
			}
		})
	}
}

func testMigrationLockRecordsWaitAndHold(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	tracer := &lockPIDTracer{pid: make(chan int32, 1)}
	st, err := OpenTraced(ctx, emptyDatabase(t), tracer)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); st.Close() }()
	holder, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, "select pg_advisory_xact_lock(1208001)"); err != nil {
		t.Fatal(err)
	}
	gate, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gate.Rollback(ctx) }()
	if _, err := gate.Exec(ctx, "select pg_advisory_xact_lock(1208002)"); err != nil {
		t.Fatal(err)
	}
	obs := &lockRecorder{}
	st.Pool().SetLockObserver(obs)
	all, err := migrations.All()
	if err != nil || len(all) == 0 {
		t.Fatalf("migrations: %v, %d", err, len(all))
	}
	all[0].SQL = "select pg_advisory_xact_lock(1208002);\n" + all[0].SQL
	done := make(chan error, 1)
	go func() { _, err := st.apply(ctx, all[0]); done <- err }()
	var backend int32
	select {
	case backend = <-tracer.pid:
	case err := <-done:
		t.Fatalf("migration before lock: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	waitForLockSeries(t, ctx, st.Pool(), backend)
	time.Sleep(300 * time.Millisecond)
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	waitForLockSeries(t, ctx, st.Pool(), backend)
	if w, h := obs.counts(); w != 1 || h != 0 {
		t.Fatalf("migration still open: waits=%d holds=%d", w, h)
	}
	if err := gate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if w, h := obs.counts(); w != 1 || h != 1 {
		t.Fatalf("ended: waits=%d holds=%d", w, h)
	}
	obs.mu.Lock()
	defer obs.mu.Unlock()
	if obs.waits[0].label != "migrate" || obs.waits[0].duration < 300*time.Millisecond {
		t.Fatalf("wait: %+v", obs.waits[0])
	}
}

func lockMetric(t *testing.T, reg *metrics.Registry, family string) float64 {
	t.Helper()
	return lockMetricFor(t, reg, family, "apply_fact")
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
	t.Fatalf("missing %s sample", family)
	return 0
}

func TestBlockedLockIsSampledWithoutDoubleCounting(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	st := emptyStore(t)
	holder, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, "select pg_advisory_xact_lock(hashtext('legion.apply_fact'))"); err != nil {
		t.Fatal(err)
	}
	reg := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	st.Pool().SetLockObserver(reg.LockObserver())
	pid := make(chan int32, 1)
	done := make(chan error, 1)
	start := time.Now()
	go func() {
		done <- Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			pid <- int32(tx.Conn().PgConn().PID())
			return takeXactLock(ctx, tx, "apply_fact", false, testFactLockSQL)
		})
	}()
	var backend int32
	select {
	case backend = <-pid:
	case err := <-done:
		t.Fatalf("begin: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	waitForLockSeries(t, ctx, st.Pool(), backend)
	time.Sleep(300 * time.Millisecond)
	reg.SampleLockWaits()
	first := lockMetric(t, reg, "legion_lock_wait_seconds_total")
	if first < 0.3 {
		t.Fatalf("sample while blocked = %g, want at least 0.3 seconds", first)
	}
	if takes := lockMetric(t, reg, "legion_lock_takes_total"); takes != 0 {
		t.Fatalf("blocked lock takes = %g, want 0", takes)
	}
	time.Sleep(100 * time.Millisecond)
	reg.SampleLockWaits()
	second := lockMetric(t, reg, "legion_lock_wait_seconds_total")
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
	final := lockMetric(t, reg, "legion_lock_wait_seconds_total")
	if final < second || final > wall+0.05 {
		t.Fatalf("final wait %g, second sample %g, enclosing wall %g", final, second, wall)
	}
	if takes := lockMetric(t, reg, "legion_lock_takes_total"); takes != 1 {
		t.Fatalf("completed lock takes = %g, want 1", takes)
	}
}

func TestCancelledBlockedLockAccountsItsWait(t *testing.T) {
	ctx := context.Background()
	st := emptyStore(t)
	holder, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, "select pg_advisory_xact_lock(hashtext('legion.apply_fact'))"); err != nil {
		t.Fatal(err)
	}
	reg := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	st.Pool().SetLockObserver(reg.LockObserver())
	waiting, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	start := time.Now()
	err = Transact(waiting, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return takeXactLock(ctx, tx, "apply_fact", false, testFactLockSQL)
	})
	elapsed := time.Since(start).Seconds()
	if err == nil {
		t.Fatal("a blocked acquisition succeeded after its deadline")
	}
	wait := lockMetric(t, reg, "legion_lock_wait_seconds_total")
	if wait < 0.8 || wait > elapsed+0.1 {
		t.Fatalf("cancelled wait = %g seconds, enclosing elapsed = %g", wait, elapsed)
	}
	if takes := lockMetric(t, reg, "legion_lock_takes_total"); takes != 0 {
		t.Fatalf("cancelled lock takes = %g, want 0", takes)
	}
}

func TestCancelledFactTurnAccountsItsWait(t *testing.T) {
	st := emptyStore(t)
	reg := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	st.Pool().SetLockObserver(reg.LockObserver())
	release, err := st.Pool().FactTurn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	waiting, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	start := time.Now()
	_, err = st.Pool().FactTurn(waiting)
	elapsed := time.Since(start).Seconds()
	if err == nil {
		t.Fatal("a blocked fact turn succeeded after its deadline")
	}
	wait := lockMetricFor(t, reg, "legion_lock_wait_seconds_total", "fact_turn")
	if wait < 0.8 || wait > elapsed+0.1 {
		t.Fatalf("cancelled wait = %g seconds, enclosing elapsed = %g", wait, elapsed)
	}
	if takes := lockMetricFor(t, reg, "legion_lock_takes_total", "fact_turn"); takes != 1 {
		t.Fatalf("fact turn takes = %g, want only the holder's take", takes)
	}
}

func TestDelayedReentrantTakeKeepsOnlySampledWait(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	st := emptyStore(t)
	reg := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	observer := &countingMetricObserver{Registry: reg}
	st.Pool().SetLockObserver(observer)
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			if err := takeXactLock(ctx, tx, "apply_fact", false, testFactLockSQL); err != nil {
				return err
			}
			close(started)
			return takeXactLock(ctx, tx, "apply_fact", false, "select k, pg_advisory_xact_lock(k) from (select hashtext('legion.apply_fact')::bigint as k, pg_sleep(1)) key")
		})
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("first take: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	before := lockMetric(t, reg, "legion_lock_wait_seconds_total")
	time.Sleep(300 * time.Millisecond)
	reg.SampleLockWaits()
	sampled := lockMetric(t, reg, "legion_lock_wait_seconds_total")
	if sampled-before < 0.2 {
		t.Fatalf("sampled reentrant latency %g, want at least 0.2", sampled-before)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	reg.SampleLockWaits()
	final := lockMetric(t, reg, "legion_lock_wait_seconds_total")
	if final != sampled {
		t.Fatalf("unsampled reentrant remainder was counted: sampled=%g final=%g", sampled, final)
	}
	if takes := lockMetric(t, reg, "legion_lock_takes_total"); takes != 1 {
		t.Fatalf("reentrant lock takes = %g, want 1", takes)
	}
	if holds := observer.holds.Load(); holds != 1 {
		t.Fatalf("reentrant lock holds = %d, want 1", holds)
	}
}

func testMigrationLockRecordsRollback(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	tracer := &lockPIDTracer{pid: make(chan int32, 1)}
	st, err := OpenTraced(ctx, emptyDatabase(t), tracer)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); st.Close() }()
	holder, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, "select pg_advisory_xact_lock(1208001)"); err != nil {
		t.Fatal(err)
	}
	gate, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gate.Rollback(ctx) }()
	if _, err := gate.Exec(ctx, "select pg_advisory_xact_lock(1208002)"); err != nil {
		t.Fatal(err)
	}
	obs := &lockRecorder{}
	st.Pool().SetLockObserver(obs)
	done := make(chan error, 1)
	go func() {
		_, err := st.apply(ctx, migrations.Migration{Version: 1, Name: "bad", SQL: "select pg_advisory_xact_lock(1208002); select 1 / 0"})
		done <- err
	}()
	var backend int32
	select {
	case backend = <-tracer.pid:
	case err := <-done:
		t.Fatalf("migration before lock: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	waitForLockSeries(t, ctx, st.Pool(), backend)
	time.Sleep(300 * time.Millisecond)
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	waitForLockSeries(t, ctx, st.Pool(), backend)
	if waits, holds := obs.counts(); waits != 1 || holds != 0 {
		t.Fatalf("open: waits=%d holds=%d", waits, holds)
	}
	if err := gate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil {
		t.Fatal("invalid migration unexpectedly succeeded")
	}
	if waits, holds := obs.counts(); waits != 1 || holds != 1 {
		t.Fatalf("rollback: waits=%d holds=%d, want one each", waits, holds)
	}
	obs.mu.Lock()
	defer obs.mu.Unlock()
	if obs.waits[0].label != "migrate" || obs.waits[0].duration < 300*time.Millisecond || obs.holds[0].label != "migrate" {
		t.Fatalf("observations: %+v %+v", obs.waits, obs.holds)
	}
}
