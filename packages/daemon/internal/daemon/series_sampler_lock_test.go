package daemon

import (
	"bufio"
	"context"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

func sampledFactWait(t *testing.T, reg *metrics.Registry) float64 {
	t.Helper()
	response := httptest.NewRecorder()
	reg.Handler().ServeHTTP(response, httptest.NewRequest("GET", "/metrics", nil))
	scan := bufio.NewScanner(strings.NewReader(response.Body.String()))
	for scan.Scan() {
		if value, ok := strings.CutPrefix(scan.Text(), `legion_lock_wait_seconds_total{lock="apply_fact",project="TEST"} `); ok {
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
	t.Fatal("missing apply_fact wait series")
	return 0
}

func TestSamplerReportsBlockedLockBeforeRelease(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	st, err := store.Open(ctx, testdb.Database(t, "sampler_lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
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
	sampler := &seriesSampler{}
	sampler.addLockWaits(reg)
	go sampler.run(ctx)
	pid := make(chan int32, 1)
	done := make(chan error, 1)
	started := time.Now()
	go func() {
		done <- store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			pid <- int32(tx.Conn().PgConn().PID())
			return intake.SerializeFacts(ctx, tx)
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
	for {
		var waiting bool
		if err := st.Pool().QueryRow(ctx, "select exists(select 1 from pg_stat_activity where pid=$1 and "+lockwaittest.WaitingOn("advisory")+")", backend).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("lock returned before blocking: %v", err)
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
			sampled = sampledFactWait(t, reg)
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
	elapsed := time.Since(started).Seconds()
	final := sampledFactWait(t, reg)
	if final < sampled || final > elapsed+0.1 {
		t.Fatalf("sampled wait %g, final wait %g, enclosing elapsed %g", sampled, final, elapsed)
	}
}
