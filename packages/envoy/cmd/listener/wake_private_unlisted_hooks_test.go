package main

import (
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	heldPrivateLine = privateWakeUnlistedLine
	unlistedSeries  = privateWakeUnlistedMetric
)

// holdWakesBy has h take private's reads, as the listener's start wires them (main.go), and
// answers a reading of envoy_listener_private_wake_projects_unlisted: -1 where /metrics serves no
// such series.
func holdWakesBy(t *testing.T, h *legionHandoff, private *privateProjects) func() int64 {
	t.Helper()
	met := metrics.New()
	h.watchPrivateProjects(private, met)
	return func() int64 {
		t.Helper()
		return servedSample(t, met, unlistedSeries)
	}
}

func servedSample(t *testing.T, met *metrics.Registry, series string) int64 {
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
	return -1
}
