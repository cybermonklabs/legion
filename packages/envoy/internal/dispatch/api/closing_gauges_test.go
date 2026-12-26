package api

import (
	"context"
	"log/slog"
	"maps"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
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
	logged := &logtest.Buffer{}
	served := directServer(Deps{Store: linked, PollClock: polls, Logger: slog.New(slog.NewJSONHandler(logged, nil))})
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
	closingFor := func(key string, age time.Duration) {
		t.Helper()
		tag, err := database.Pool.Exec(t.Context(), `
			update project_visibility_states set closing_since = clock_timestamp() - make_interval(secs => $2) where project_key = $1
		`, key, age.Seconds())
		if err != nil || tag.RowsAffected() != 1 {
			t.Errorf("move %s's closing_since %s back: %d rows (%v), want its one state row", key, age, tag.RowsAffected(), err)
		}
	}

	polls.AwaitArmedAt(t, "step 1: the loop's wait of 15 seconds after its first read, which it reads before the clock moves", start.Add(15*time.Second))
	scraped("step 1: after the first read, CLOSE closing", 1)

	markClosing(t, database, "NEXT")
	closingFor("CLOSE", 90*time.Second)
	scraped("step 2: NEXT marked closing, before the loop's next read: a scrape runs no SQL and answers the last read", 1)
	polls.Set(start.Add(15 * time.Second))
	polls.AwaitArmedAt(t, "step 2: the loop's wait of 15 seconds after its second read", start.Add(30*time.Second))
	read := scraped("step 2: after the second read, CLOSE and NEXT closing", 2)
	if read[oldest] < 90 {
		t.Errorf("step 2: after the second read, CLOSE closing for 90 seconds: %s = %v, want at least 90", oldest, read[oldest])
	}
	kept := func(step string) {
		t.Helper()
		if gauges := closingGauges(t, registry); !maps.Equal(gauges, read) {
			t.Errorf("%s: /metrics answers %v, want %v, the last successful read's", step, gauges, read)
		}
	}

	link.Freeze()
	kept("step 3: the database unreachable")
	before := logged.Len()
	polls.Set(start.Add(30 * time.Second))
	polls.AwaitArmedAt(t, "step 3: the loop's wait of 15 seconds after its third read, which fails", start.Add(45*time.Second))
	written := logged.String()[before:]
	if _, warned := logtest.LineWhere(logtest.JSONLines(t, written), func(line map[string]any) bool {
		cause, _ := line["error"].(string)
		return line["level"] == slog.LevelWarn.String() && cause != ""
	}); !warned {
		t.Errorf("step 3: the failed read logged %q, want a warning that holds its error", written)
	}
	kept("step 3: after the failed read")

	link.Restore()
	markClosing(t, database, "OPEN")
	closingFor("CLOSE", 10*time.Minute)
	polls.Set(start.Add(45 * time.Second))
	polls.AwaitArmedAt(t, "step 4: the loop's wait of 15 seconds after its fourth read", start.Add(60*time.Second))
	refreshed := scraped("step 4: the database reachable again, CLOSE, NEXT and OPEN closing", 3)
	if refreshed[oldest] < 600 {
		t.Errorf("step 4: the database reachable again, CLOSE closing for 10 minutes: %s = %v, want at least 600", oldest, refreshed[oldest])
	}
}
