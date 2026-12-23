package api

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
)

const (
	speedPrioritiesBound = 2 * time.Second
	speedPrioritiesRatio = 5.0
	speedPrioritySummary = 300 * time.Millisecond
)

const speedRuns = 21

const speedWarmups = speedCustomPlans

type speedTiming struct {
	name string
	runs []time.Duration
}

func (s speedTiming) least() time.Duration {
	return slices.Min(s.runs)
}

func (s speedTiming) String() string {
	readings := make([]string, 0, len(s.runs))
	for _, run := range s.runs {
		readings = append(readings, fmt.Sprintf("%.1f", msOf(run)))
	}
	return fmt.Sprintf("%s: %.1f ms (least of %v ms)", s.name, msOf(s.least()), readings)
}

type speedTimings struct {
	pagedIssues    speedTiming
	prioritiesFull speedTiming
	prioritiesLite speedTiming
	unsettledRuns  []string
}

// TestPrioritiesReadTimeOnTheClock is TestPrioritiesReadSpeed's check in time, in benchtime's
// timing lane (benchtime.TimingEnv): over a corpus of its own, built as TestPrioritiesReadSpeed's
// is (seedSpeedCorpus), the whole body under two seconds and at most five times the paged listing
// of every open issue, and the summary the navigation rail reads under 300 ms, since it is drawn
// on every page, each the least of speedRuns runs. It fails too when a prepared statement it
// reads on the pool's idle connections, and that the timed runs ran, had run fewer than
// speedCustomPlans times on its connection before them, or when none of those statements ran
// (assertSpeedPlansSettled). The times are the machine's as much as the read's, so CI never opens
// the lane; the work each read costs is TestPrioritiesReadSpeed's, which every run holds.
//
// If this test fails because it is brittle, delete it.
//
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it holds readings of the machine's clock to their bounds, which the load of the package's parallel tests could push past.
func TestPrioritiesReadTimeOnTheClock(t *testing.T) {
	benchtime.Timing(t, os.Getenv(benchtime.TimingEnv))
	corpus := seedSpeedCorpus(t)
	assertSpeedPriorities(t, corpus)
	readings := timeSpeedOperations(t, corpus)
	t.Log(readings.pagedIssues.String())
	t.Log(readings.prioritiesFull.String())
	t.Log(readings.prioritiesLite.String())
	if len(readings.unsettledRuns) > 0 {
		t.Fatalf("the timed runs ran a prepared statement that had run fewer than %d times on its connection before them, or ran none the counts show:\n%s",
			speedCustomPlans, strings.Join(readings.unsettledRuns, "\n"))
	}
	paged, full, summary := readings.pagedIssues.least(), readings.prioritiesFull.least(), readings.prioritiesLite.least()
	ratio := float64(full) / float64(paged)
	t.Logf("%s costs %.2fx the paged listing of every open issue in time, at most %.2fx", speedPriorityFullName, ratio, speedPrioritiesRatio)
	if full >= speedPrioritiesBound {
		t.Errorf("%s took %.1f ms over %d issues and %d priorities at the least of %d runs, want under %v",
			speedPriorityFullName, msOf(full), speedCorpusIssues, speedCorpusPriorities, speedRuns, speedPrioritiesBound)
	}
	if ratio > speedPrioritiesRatio {
		t.Errorf("%s took %.1f ms against the paged listing's %.1f ms, the least of %d runs each (%.2fx), want at most %.2fx",
			speedPriorityFullName, msOf(full), msOf(paged), speedRuns, ratio, speedPrioritiesRatio)
	}
	if summary >= speedPrioritySummary {
		t.Errorf("the priorities summary took %.1f ms at the least of %d runs, want under %v", msOf(summary), speedRuns, speedPrioritySummary)
	}
}

func timeSpeedOperations(t *testing.T, corpus speedCorpusShape) speedTimings {
	t.Helper()
	ctx := context.Background()
	timings := speedTimings{
		pagedIssues:    speedTiming{name: "the paged listing of every open issue"},
		prioritiesFull: speedTiming{name: speedPriorityFullName},
		prioritiesLite: speedTiming{name: "the priorities summary"},
	}
	operations := []struct {
		into *speedTiming
		run  func()
	}{
		{&timings.pagedIssues, func() { speedRequest(t, ctx, corpus, speedPagedListingTarget) }},
		{&timings.prioritiesFull, func() { speedRequest(t, ctx, corpus, "/api/v1/priorities") }},
		{&timings.prioritiesLite, func() { speedRequest(t, ctx, corpus, "/api/v1/priorities?summary=true") }},
	}
	for range speedWarmups {
		for _, operation := range operations {
			operation.run()
		}
	}
	before := speedPlanRuns(t, corpus)
	for pass := range speedRuns {
		order := slices.Clone(operations)
		if pass%2 == 1 {
			slices.Reverse(order)
		}
		for _, operation := range order {
			started := time.Now()
			operation.run()
			operation.into.runs = append(operation.into.runs, time.Since(started))
		}
	}
	timings.unsettledRuns = assertSpeedPlansSettled(before, speedPlanRuns(t, corpus))
	return timings
}

type speedPrepared struct {
	backend int32
	name    string
}

type speedPreparedRuns struct {
	runs      int64
	statement string
}

func speedPlanRuns(t *testing.T, corpus speedCorpusShape) map[speedPrepared]speedPreparedRuns {
	t.Helper()
	ctx := context.Background()
	prepared := map[speedPrepared]speedPreparedRuns{}
	for _, connection := range corpus.server.deps.Store.Pool.AcquireAllIdle(ctx) {
		rows, err := connection.Query(ctx,
			`select pg_backend_pid(), name, generic_plans + custom_plans, left(regexp_replace(statement, '\s+', ' ', 'g'), 100) from pg_prepared_statements`,
			pgx.QueryExecModeSimpleProtocol)
		if err != nil {
			connection.Release()
			t.Fatalf("read the plans prepared on a connection: %v", err)
		}
		for rows.Next() {
			var key speedPrepared
			var runs speedPreparedRuns
			if err := rows.Scan(&key.backend, &key.name, &runs.runs, &runs.statement); err != nil {
				rows.Close()
				connection.Release()
				t.Fatalf("read a prepared statement's plans: %v", err)
			}
			prepared[key] = runs
		}
		rows.Close()
		err = rows.Err()
		connection.Release()
		if err != nil {
			t.Fatalf("read the plans prepared on a connection: %v", err)
		}
	}
	return prepared
}

func assertSpeedPlansSettled(before, after map[speedPrepared]speedPreparedRuns) []string {
	unsettled := []string{}
	ran := 0
	for key, now := range after {
		earlier := before[key].runs
		if now.runs == earlier {
			continue
		}
		ran++
		if earlier < speedCustomPlans {
			unsettled = append(unsettled, fmt.Sprintf("backend %d ran %q %d times before the timed passes and %d times in them",
				key.backend, now.statement, earlier, now.runs-earlier))
		}
	}
	if ran == 0 {
		unsettled = append(unsettled, fmt.Sprintf("none of the %d prepared statements read on the pool's idle connections ran in the timed passes", len(after)))
	}
	slices.Sort(unsettled)
	return unsettled
}
