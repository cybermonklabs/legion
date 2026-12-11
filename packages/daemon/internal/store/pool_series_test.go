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
)

func TestPoolAcquisitionRecordsRealWait(t *testing.T) {
	for _, name := range []string{"transaction", "connection"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			u, err := url.Parse(emptyDatabase(t))
			if err != nil {
				t.Fatal(err)
			}
			q := u.Query()
			q.Set("pool_max_conns", "1")
			u.RawQuery = q.Encode()
			st, err := Open(ctx, u.String())
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			held, err := st.Pool().pool.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			reg := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
			ctx = metrics.With(ctx, reg)
			started := make(chan struct{})
			done := make(chan error, 1)
			go func() {
				close(started)
				if name == "transaction" {
					tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
					if err == nil {
						err = tx.Rollback(ctx)
					}
					done <- err
					return
				}
				conn, release, err := st.Pool().acquire(ctx)
				if err == nil {
					conn.Release()
					release()
				}
				done <- err
			}()
			<-started
			select {
			case err := <-done:
				held.Release()
				t.Fatalf("acquire returned before release: %v", err)
			case <-time.After(200 * time.Millisecond):
			}
			held.Release()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			response := httptest.NewRecorder()
			reg.Handler().ServeHTTP(response, httptest.NewRequest("GET", "/metrics", nil))
			scan := bufio.NewScanner(strings.NewReader(response.Body.String()))
			values := map[string]float64{}
			for scan.Scan() {
				for _, suffix := range []string{"count", "sum"} {
					prefix := fmt.Sprintf(`legion_db_pool_acquire_seconds_%s{project="TEST"} `, suffix)
					if text, ok := strings.CutPrefix(scan.Text(), prefix); ok {
						value, err := strconv.ParseFloat(text, 64)
						if err != nil {
							t.Fatal(err)
						}
						values[suffix] = value
					}
				}
			}
			if err := scan.Err(); err != nil {
				t.Fatal(err)
			}
			if values["count"] != 1 || values["sum"] < 0.15 {
				t.Fatalf("acquisition samples = %v, want one wait of at least 0.15s", values)
			}
		})
	}
}
