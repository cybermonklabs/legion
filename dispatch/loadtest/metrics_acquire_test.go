package main

import (
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/internal/metrics"
)

func TestTheServedPoolWaitsReachTheReport(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	pool := [2]string{"pool", "requests"}
	registry.NewGaugeSetFunc("dispatch_db_pool_waiting", "Acquires of the pool in progress.", func() []metrics.GaugeSample {
		return []metrics.GaugeSample{{Labels: [][2]string{pool}, Value: 2}}
	})
	waits := registry.NewHistogram(store.PoolAcquireMetric, "Waits for a connection.", metrics.LimitBuckets).Series(pool)
	server := httptest.NewServer(registry.Handler())
	defer server.Close()
	scrape := func(at int) sample {
		t.Helper()
		series, err := scrapeMetrics(server.URL)
		if err != nil {
			t.Fatal(err)
		}
		return metricsSample(at, series)
	}

	waits.Observe(0.001)
	before := scrape(0)
	for range 98 {
		waits.Observe(0.004)
	}
	waits.Observe(45)
	waits.Observe(45)
	scrapes := []sample{before, scrape(5)}
	got := summarizeMetrics(scrapes, counterIncreases(scrapes), 50)

	read := func(value *float64) any {
		if value == nil {
			return "absent"
		}
		return *value
	}
	requests := got.Pools["requests"]
	if requests.WaitingMax == nil || *requests.WaitingMax != 2 {
		t.Fatalf("the pool gauge beside the waits reads %v, want 2", requests.WaitingMax)
	}
	if requests.Checkouts == nil || *requests.Checkouts != 100 {
		t.Errorf("the window's acquires = %v, want the 100 made between the scrapes", read(requests.Checkouts))
	}
	if got.CheckoutsPerRequest == nil || *got.CheckoutsPerRequest != 2 {
		t.Errorf("acquires per answered request = %v, want 100 over 50", read(got.CheckoutsPerRequest))
	}
	if requests.AcquireP99Ms == nil || *requests.AcquireP99Ms != 60_000 {
		t.Errorf("the p99 wait = %v ms, want the 60000 ms limit that the two 45 s waits are under", read(requests.AcquireP99Ms))
	}
}
