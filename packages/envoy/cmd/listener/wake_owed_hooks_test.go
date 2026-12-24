package main

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The owed-wake tests reach the listener's owed wakes through these hooks alone, so a run against
// main's code swaps this file for one with main's behaviour.

func sweepOwedWakes(t *testing.T, h *legionHandoff) {
	t.Helper()
	h.sweepOwed(testwait.Context(t), true)
}

func startOwedWakeLandings(t *testing.T, h *legionHandoff) {
	t.Helper()
	h.landed = make(chan string, owedWakeHints)
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.runOwedWakes(ctx, nil) // no sweep: only an entry landing through the routes settles a wake
	}()
	t.Cleanup(func() {
		stop()
		<-done
	})
}

func routePrivateWakes(t *testing.T, h *legionHandoff, projects ...string) {
	t.Helper()
	lanes, err := newPrivateWakeLanes(projects)
	if err != nil {
		t.Fatalf("map the private wake lanes of %v: %v", projects, err)
	}
	h.privateWakes = lanes
}

func owedWakesOf(t *testing.T, h *legionHandoff, report wakeReport) int {
	t.Helper()
	value, revision, err := h.agentStore().Owed(testwait.Context(t), owedWakeKey(report))
	if err != nil {
		t.Fatalf("read the owed wakes of %+v: %v", report, err)
	}
	if revision == 0 {
		return 0
	}
	var record owedWakes
	if err := json.Unmarshal(value, &record); err != nil {
		t.Fatalf("decode the owed wakes of %+v: %v", report, err)
	}
	return len(record.Wakes)
}

func passOwedWakeOverdue(t *testing.T, h *legionHandoff) {
	t.Helper()
	fake, ok := h.clock.(*clocktest.Fake)
	if !ok {
		t.Fatalf("the hand-off's clock is %T, want the test clock", h.clock)
	}
	fake.Advance(owedWakeOverdue)
}

func watchOwedOverdue(t *testing.T, h *legionHandoff) func() int64 {
	t.Helper()
	met := metrics.New()
	h.owedOverdue = newOwedWakesOverdueGauge(met)
	return func() int64 {
		t.Helper()
		for line := range strings.Lines(registryBody(t, met)) {
			if value, ok := strings.CutPrefix(strings.TrimSpace(line), owedWakesOverdueMetric+" "); ok {
				read, err := strconv.ParseInt(value, 10, 64)
				if err != nil {
					t.Fatalf("read the sample %q: %v", line, err)
				}
				return read
			}
		}
		t.Fatalf("/metrics shows no %s", owedWakesOverdueMetric)
		return 0
	}
}
