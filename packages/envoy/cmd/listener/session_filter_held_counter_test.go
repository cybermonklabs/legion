package main

import (
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func heldMetrics(t *testing.T, rig *sessionConsumerRig) (counted func(writer, cause string) int64, held func() int64) {
	t.Helper()
	rig.deps.consumers.interestRowHeld = newInterestRowHeldCounter(rig.harness.metrics)
	serveInterestRowsHeld(rig.harness.metrics, rig.deps.consumers)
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

func repairConsumer(t *testing.T, rig *relayRig, sessionID string) error {
	t.Helper()
	return rig.deps.consumers.repairRegistered(testwait.Context(t), rig.deps, sessionID, repairFloor{}, repairAfterRegistration).lost
}
