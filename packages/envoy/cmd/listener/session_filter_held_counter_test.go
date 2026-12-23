package main

import (
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A label value holds spaces ("relay restart"), so a series is matched by its whole text before
// the value, not cut at the first space as counterValue cuts it.
func heldMetrics(t *testing.T, rig *sessionConsumerRig) (counted func(writer, cause string) int64, held func() int64) {
	t.Helper()
	serveInterestRowHeld(rig.harness.metrics, rig.deps.consumers)
	read := func(series string) int64 {
		t.Helper()
		for line := range strings.Lines(metricsBody(t, rig.harness)) {
			if value, found := strings.CutPrefix(strings.TrimSpace(line), series); found {
				count, err := strconv.ParseInt(value, 10, 64)
				if err != nil {
					t.Fatalf("metrics line %q does not carry a count: %v", line, err)
				}
				return count
			}
		}
		return -1
	}
	counted = func(writer, cause string) int64 {
		t.Helper()
		return read(interestRowHeldMetric + `{writer="` + writer + `",cause="` + cause + `"} `)
	}
	held = func() int64 {
		t.Helper()
		return read(interestRowsHeldMetric + " ")
	}
	return counted, held
}

func recheckHeld(t *testing.T, rig *sessionConsumerRig) {
	t.Helper()
	rig.deps.consumers.recheckHeldRows(testwait.Context(t), rig.harness.registry, rig.harness.sessions)
}

// Over a held row the fence ends unwritten by design, so only a lost connection makes the repair
// run again.
func repairConsumer(t *testing.T, rig *relayRig, sessionID string) error {
	t.Helper()
	return rig.deps.consumers.repairRegistered(testwait.Context(t), rig.deps, sessionID, 0, repairAfterRegistration).lost
}
