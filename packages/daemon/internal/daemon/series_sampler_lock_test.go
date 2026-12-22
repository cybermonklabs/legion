package daemon

import (
	"bufio"
	"context"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func sampledBarrierWait(t *testing.T, reg *metrics.Registry) float64 {
	t.Helper()
	response := httptest.NewRecorder()
	reg.Handler().ServeHTTP(response, httptest.NewRequest("GET", "/metrics", nil))
	scan := bufio.NewScanner(strings.NewReader(response.Body.String()))
	for scan.Scan() {
		if value, ok := strings.CutPrefix(scan.Text(), `legion_lock_wait_seconds_total{lock="barrier",project="TEST"} `); ok {
			n, err := strconv.ParseFloat(value, 64)
			if err != nil {
				t.Fatal(err)
			}
			return n
		}
	}
	if err := scan.Err(); err != nil {
		t.Fatal(err)
	}
	t.Fatal("missing barrier wait series")
	return 0
}

func TestSamplerReportsBlockedLockBeforeRelease(t *testing.T) {
	t.Parallel()
	const project = "TEST"
	reg := metrics.New(project, metrics.BuildInfo{}, metrics.Sets{})
	st, err := store.Open(t.Context(), testdb.Database(t, "sampler_lock"), pg.WithLockObserver(reg.LockObserver()))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	st.Pool().UseProject(project)
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	holder, err := st.Pool().BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if err := treelock.HoldExclusiveForTests(ctx, holder, project); err != nil {
		t.Fatal(err)
	}
	holderPID := int32(holder.Conn().PgConn().PID())
	baseline := sampledBarrierWait(t, reg)
	sampler := &seriesSampler{}
	sampler.addLockWaits(reg)
	go sampler.run(ctx)
	var entered atomic.Bool
	done := make(chan error, 1)
	started := time.Now()
	go func() {
		done <- store.TransactScoped(ctx, st.Pool(), "sample a blocked project barrier", treelock.Exclusive(), func(context.Context, pgx.Tx) error {
			entered.Store(true)
			return nil
		})
	}()
	for {
		var waiting bool
		// Check the new two-key barrier, not the legacy global lock which an exclusive take also acquires.
		if err := st.Pool().QueryRow(ctx, `select exists (select 1 from pg_stat_activity a
			where a.datname = current_database() and $1::int = any(pg_blocking_pids(a.pid))
			and exists (select 1 from pg_locks l where l.pid = a.pid and l.locktype = 'advisory'
				and not l.granted and l.classid = 1208004 and l.objsubid = 2))`, holderPID).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("transaction returned before blocking on the holder: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	var sampled float64
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.NewTimer(17 * time.Second)
	defer deadline.Stop()
	for sampled == 0 {
		select {
		case <-ticker.C:
			sampled = sampledBarrierWait(t, reg) - baseline
		case err := <-done:
			t.Fatalf("lock returned before sampling: %v", err)
		case <-deadline.C:
			t.Fatal("sampler did not report the blocked lock within one interval")
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !entered.Load() {
		t.Fatal("the transaction did not enter its write after the barrier was released")
	}
	elapsed := time.Since(started).Seconds()
	final := sampledBarrierWait(t, reg) - baseline
	if final < sampled || final > elapsed+0.1 {
		t.Fatalf("sampled wait %g, final wait %g, enclosing elapsed %g", sampled, final, elapsed)
	}
}
