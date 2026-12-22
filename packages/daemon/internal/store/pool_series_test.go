package store

import (
	"bufio"
	"context"
	"fmt"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

func TestPoolAcquisitionRecordsRealWait(t *testing.T) {
	for _, row := range []struct {
		name  string
		class pg.Class
	}{{"transaction", pg.ClassAPI}, {"connection", pg.ClassOutbox}} {
		t.Run(row.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			u, err := url.Parse(emptyDatabase(t))
			if err != nil {
				t.Fatal("test database URL does not parse")
			}
			q := u.Query()
			q.Set("pool_max_conns", "1")
			u.RawQuery = q.Encode()
			st, err := Open(ctx, u.String())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(st.Close)
			pool := st.PG()
			held, release, err := pool.Acquire(pg.InClass(ctx, pg.ClassBoot))
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			defer held.Release()
			initial := pool.ClassCounts()
			empty := pool.Stat().EmptyAcquireCount()
			if got := pool.Stat().AcquiredConns(); got != 1 || initial[pg.ClassBoot].InUse != 1 || initial[row.class].Wait.Count != 0 {
				t.Fatalf("fixture: acquired=%d, boot=%+v, %s=%+v", got, initial[pg.ClassBoot], row.class, initial[row.class])
			}
			reg := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
			reg.SetClassCountsSource(pool.ClassCounts)
			started := make(chan struct{})
			acquired := make(chan struct{})
			finish := make(chan struct{})
			done := make(chan error, 1)
			go func() {
				ctx := pg.InClass(ctx, row.class)
				close(started)
				if row.name == "transaction" {
					tx, err := pool.BeginRaw(ctx, pgx.TxOptions{})
					if err == nil {
						close(acquired)
						select {
						case <-finish:
						case <-ctx.Done():
						}
						err = tx.Rollback(context.WithoutCancel(ctx))
					}
					done <- err
					return
				}
				conn, unmark, err := pool.Acquire(ctx)
				if err == nil {
					close(acquired)
					select {
					case <-finish:
					case <-ctx.Done():
					}
					conn.Release()
					unmark()
				}
				done <- err
			}()
			<-started
			select {
			case <-acquired:
				t.Fatal("acquire came back before the only connection was returned")
			case err := <-done:
				t.Fatalf("acquire failed before release: %v", err)
			case <-time.After(250 * time.Millisecond):
			}
			if got := pool.ClassCounts()[row.class]; got.InUse != 0 || got.Wait.Count != 0 {
				t.Fatalf("pending %s hand-out had already recorded use or a wait: %+v", row.class, got)
			}
			held.Release()
			release()
			select {
			case <-acquired:
			case err := <-done:
				t.Fatalf("acquire after release: %v", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			counts := pool.ClassCounts()
			stat := pool.Stat()
			if got := counts[row.class]; got.InUse != 1 || got.Wait.Count != 1 || got.Wait.Sum < 0.15 || stat.AcquiredConns() != 1 || stat.EmptyAcquireCount() != empty+1 {
				t.Fatalf("open %s hand-out: %+v, acquired=%d empty acquires=%d (before %d)", row.class, got, stat.AcquiredConns(), stat.EmptyAcquireCount(), empty)
			}
			assertClassWaitSample(t, reg, row.class, 1, 1, counts[row.class].Wait.Sum)
			for class, before := range initial {
				if class == row.class {
					continue
				}
				if got := counts[class]; got.Wait.Count != before.Wait.Count || got.InUse != 0 {
					t.Errorf("%s changed for a %s hand-out: before=%+v now=%+v", class, row.class, before, got)
				}
			}
			close(finish)
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if stat := pool.Stat(); stat.AcquiredConns() != 0 {
				t.Fatalf("after release: acquired=%d, want 0", stat.AcquiredConns())
			}
			assertClassWaitSample(t, reg, row.class, 0, 1, counts[row.class].Wait.Sum)
		})
	}
}

func assertClassWaitSample(t *testing.T, reg *metrics.Registry, class pg.Class, inUse, count, sum float64) {
	t.Helper()
	response := httptest.NewRecorder()
	reg.Handler().ServeHTTP(response, httptest.NewRequest("GET", "/metrics", nil))
	scan := bufio.NewScanner(strings.NewReader(response.Body.String()))
	want := map[string]float64{
		"legion_db_connections_in_use":            inUse,
		"legion_db_connection_wait_seconds_count": count,
		"legion_db_connection_wait_seconds_sum":   sum,
	}
	suffix := fmt.Sprintf(`{class=%q,project="TEST"} `, class)
	for scan.Scan() {
		for family, expected := range want {
			if text, ok := strings.CutPrefix(scan.Text(), family+suffix); ok {
				value, err := strconv.ParseFloat(text, 64)
				if err != nil || value != expected {
					t.Errorf("%s%s%s: want %g (parse error: %v)", family, suffix, text, expected, err)
				}
				delete(want, family)
			}
		}
	}
	if err := scan.Err(); err != nil {
		t.Fatal(err)
	}
	if len(want) != 0 {
		t.Fatalf("missing %s class samples: %v", class, want)
	}
}
