package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/owedwakes"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The owed-wake tests reach the listener's owed wakes through these hooks alone, so a run against
// main's code swaps this file for one with main's behaviour.

func openOwedWakes(t *testing.T, h *legionHandoff) {
	t.Helper()
	h.openOwed = owedWakeOpener(h.client, 1, slog.Default())
	if h.openOwedRecords(testwait.Context(t)) == nil {
		t.Fatal("open the owed-wake bucket")
	}
}

func closeOwedWakes(t *testing.T, h *legionHandoff) {
	t.Helper()
	h.owedStore.Store(nil)
	h.openOwed = func(context.Context) (*owedwakes.Store, error) { return nil, errNoOwedWakes }
}

func restartedHandoff(t *testing.T, rig *wakeCopiesRig) *legionHandoff {
	t.Helper()
	// A listener with nothing in memory, on the same bus, whose registry is open.
	h := &legionHandoff{client: rig.harness.client, registry: rig.harness.registry, sessions: rig.harness.sessions,
		agents: newLegionAgentRegistry(rig.agents), logger: rig.deps.delivery.logger, clock: heldToTheGiveUp(t)}
	openOwedWakes(t, h)
	return h
}

func sweepOwedWakes(t *testing.T, h *legionHandoff) {
	t.Helper()
	h.sweepOwed(testwait.Context(t), true)
}

func retryOwedWakes(t *testing.T, h *legionHandoff) {
	t.Helper()
	// Past every owed wake's next retry.
	handoffClock(t, h).Advance(owedRetryMax)
	h.sweepOwed(testwait.Context(t), false)
}

func catchLandedEntries(t *testing.T, h *legionHandoff) {
	t.Helper()
	h.landed = make(chan string, owedWakeHints)
}

func settleLandedEntries(t *testing.T, h *legionHandoff) {
	t.Helper()
	if len(h.landed) == 0 {
		t.Fatal("no entry landed through the registry's routes")
	}
	for len(h.landed) > 0 {
		h.settleLanded(testwait.Context(t), <-h.landed)
	}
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
	value, revision, err := h.owedRecords().Get(testwait.Context(t), owedWakeKey(report))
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

func owedWakeBoundOf(h *legionHandoff) time.Duration { return h.bound() }

func watchOwedWakeRetries(t *testing.T, h *legionHandoff) func() int64 {
	t.Helper()
	met := metrics.New()
	h.owedRetried = newOwedRetriesCounter(met)
	return func() int64 {
		t.Helper()
		for line := range strings.Lines(registryBody(t, met)) {
			if value, ok := strings.CutPrefix(strings.TrimSpace(line), owedRetriesMetric+" "); ok {
				read, err := strconv.ParseInt(value, 10, 64)
				if err != nil {
					t.Fatalf("read the sample %q: %v", line, err)
				}
				return read
			}
		}
		return 0
	}
}

func passOwedWakeBound(t *testing.T, h *legionHandoff) {
	t.Helper()
	handoffClock(t, h).Advance(h.bound())
}

func handoffClock(t *testing.T, h *legionHandoff) *clocktest.Fake {
	t.Helper()
	fake, ok := h.clock.(*clocktest.Fake)
	if !ok {
		t.Fatalf("the hand-off's clock is %T, want the test clock", h.clock)
	}
	return fake
}

func watchOwedWakes(t *testing.T, h *legionHandoff) (owed func() int64, lost func(reason string) int64) {
	t.Helper()
	met := metrics.New()
	h.owedGauge, h.wakesLost = newOwedWakesGauge(met), newWakesLostCounter(met)
	sample := func(series string) int64 {
		t.Helper()
		for line := range strings.Lines(registryBody(t, met)) {
			if value, ok := strings.CutPrefix(strings.TrimSpace(line), series+" "); ok {
				read, err := strconv.ParseInt(value, 10, 64)
				if err != nil {
					t.Fatalf("read the sample %q: %v", line, err)
				}
				return read
			}
		}
		t.Fatalf("/metrics shows no %s", series)
		return 0
	}
	return func() int64 { return sample(owedWakesGaugeMetric) },
		func(reason string) int64 { return sample(wakesLostMetric + `{reason="` + reason + `"}`) }
}
