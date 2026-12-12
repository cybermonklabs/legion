package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestGrantLogUsesWorkCapacityAndNeverFallsBackToRequests(t *testing.T) {
	// Not parallel: its 100 ms request deadline (context.WithTimeout below) must expire only on the held work pool, and a test beside it can slow the request past that deadline before the pool.
	ts, bearer, _ := newGrantLogServer(t)
	period := grantLogPeriod{since: time.Now().Add(-72 * time.Hour), until: time.Now().Add(-48 * time.Hour)}
	// The closure read uses the work pool too, so the held pool below fails the page there, before
	// its read: either way on work capacity and never on the request pool's.
	ts.closeByMark(t, period.until)
	if status, body := ts.grantLog(t, bearer, period.params()); status != http.StatusOK {
		t.Fatalf("grant-log before saturation = %d %s", status, body)
	}
	work, err := ts.Store.WorkPool(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	held := make([]*pgxpool.Conn, 0, 4)
	defer func() {
		for _, conn := range held {
			conn.Release()
		}
	}()
	for range 4 {
		conn, err := work.Acquire(testwait.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, conn)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/v1/grant-log?"+period.params().Encode(), nil)
	req.Header.Set("Authorization", "Bearer "+bearer)
	response := httptest.NewRecorder()
	ts.handler.ServeHTTP(response, req)
	if response.Code != http.StatusInternalServerError {
		t.Fatalf("grant-log with work saturated = %d %s; want 500, no request fallback", response.Code, response.Body.String())
	}
	if err := ts.Store.Pool.Ping(context.Background()); err != nil {
		t.Fatalf("request capacity while work saturated: %v", err)
	}
	for _, conn := range held {
		conn.Release()
	}
	held = nil
	if status, body := ts.grantLog(t, bearer, period.params()); status != http.StatusOK {
		t.Fatalf("grant-log after releasing work capacity = %d %s", status, body)
	}
}
