package api

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheClosingGaugesReadOnTheirOwnTimer(t *testing.T) {
	t.Parallel()
	const (
		count  = "envoy_dispatch_projects_closing"
		oldest = "envoy_dispatch_projects_closing_oldest_seconds"
	)
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee, visibility) values
			('CLOSE', 'Close', 'alice', 'public'), ('NEXT', 'Next', 'alice', 'public'), ('OPEN', 'Open', 'alice', 'public');
		update project_visibility_states set closing = true where project_key = 'CLOSE'
	`); err != nil {
		t.Fatalf("seed CLOSE, NEXT and OPEN, public, with CLOSE closing: %v", err)
	}
	linked, link := storetest.LinkedStore(t, database, nil)
	t.Cleanup(link.Restore)
	polls := clocktest.New(time.Now())
	start := polls.Now()
	registry := metrics.New()
	served := directServer(Deps{Store: linked, PollClock: polls})
	served.registerClosingGauges(registry)
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		served.runClosingGauges(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the closing gauges' loop to end with its context", ended)
	})
	scraped := func(step string, closing float64) map[string]float64 {
		t.Helper()
		gauges := closingGauges(t, registry)
		_, aged := gauges[oldest]
		if got, counted := gauges[count]; !counted || !aged || got != closing {
			t.Errorf("%s: /metrics answers %v, want %s %v and a sample of %s", step, gauges, count, closing, oldest)
		}
		return gauges
	}

	polls.AwaitArmedAt(t, "step 1: the loop's wait of 15 seconds after its first read, which it reads before the clock moves", start.Add(15*time.Second))
	scraped("step 1: after the first read, CLOSE closing", 1)

	markClosing(t, database, "NEXT")
	scraped("step 2: NEXT marked closing, before the loop's next read: a scrape runs no SQL and answers the last read", 1)
	polls.Set(start.Add(15 * time.Second))
	polls.AwaitArmedAt(t, "step 2: the loop's wait of 15 seconds after its second read", start.Add(30*time.Second))
	read := scraped("step 2: after the second read, CLOSE and NEXT closing", 2)

	link.Freeze()
	frozen := scraped("step 3: the database unreachable", 2)
	if frozen[oldest] != read[oldest] {
		t.Errorf("step 3: the database unreachable, %s = %v, want %v, the last read's", oldest, frozen[oldest], read[oldest])
	}
}
