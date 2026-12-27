package main

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func openOwedWakes(t *testing.T, h *legionHandoff) {
	t.Helper()
	if err := h.openOwedRecords(testwait.Context(t), 1); err != nil {
		t.Fatalf("open the owed-wake bucket: %v", err)
	}
}

func closeOwedWakes(t *testing.T, h *legionHandoff) {
	t.Helper()
	h.owedStore = nil
}

func restartedHandoff(t *testing.T, rig *wakeCopiesRig) *legionHandoff {
	t.Helper()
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
	var count int
	if err := h.owedStore.Each(testwait.Context(t), owedWakeTarget(report)+".*", func(_ string, _ []byte, _ uint64) error {
		count++
		return nil
	}); err != nil {
		t.Fatalf("read the owed wakes of %+v: %v", report, err)
	}
	return count
}

func settleLandedSession(t *testing.T, h *legionHandoff, session string) {
	t.Helper()
	h.settleLanded(testwait.Context(t), session)
}

func owedWakeBoundOf(h *legionHandoff) time.Duration { return h.bound() }

func messageKeyOf(dedupeKey string) bus.MsgKey {
	return bus.MsgIDKey(contracts.Envelope{DedupeKey: dedupeKey})
}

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
