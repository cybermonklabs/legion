package api

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestScrapeAnswersWhileThePoolIsExhausted(t *testing.T) {
	cfg, err := pg.PoolConfig(testpg.Clone(t, "metrics_pool"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 2
	raw, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(raw.Close)
	for range 2 {
		tx, err := raw.Begin(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	}
	r := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{Routes: RoutePatterns()})
	s := NewServer("127.0.0.1", 8437, Options{Metrics: r, Pool: store.NewPool(raw)})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		s.Handler.ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil).WithContext(ctx))
		answer <- w
	}()
	select {
	case w := <-answer:
		if w.Code != 200 {
			t.Fatalf("scrape returned %d", w.Code)
		}
	case <-ctx.Done():
		t.Fatal("scrape waited for an exhausted pool")
	}
}
