package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Of two server processes, one commits an issue's events, and the one that runs the outbox times each
// from that commit to the bus's answer, whichever process that is. It serves the times on /metrics, and
// the lines of its batches give their slowest event.
func TestTheServersTimeABusDeliveryFromItsCommit(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	database := storetest.Open(t)
	_, natsURL := testnats.Start(t)
	options := dispatchOptions{NATSURL: natsURL, SigningKey: multiprocessSigningKey}
	writer := startDispatchProcessWith(t, databaseURLOf(t, database), options)
	other := startDispatchProcessWith(t, databaseURLOf(t, database), options)
	writer.waitHealthy(t)
	other.waitHealthy(t)
	writer.createIssue(t)

	measured := func(process *dispatchProcess) (timed float64, line string) {
		body := string(process.call(t, http.MethodGet, "/metrics", "", http.StatusOK))
		for _, logged := range process.outboxLines(t) {
			if logged.message == sentBatch && strings.Contains(logged.text, " max_commit_to_ack_ms=") {
				line = logged.text
			}
		}
		return metricSample(t, body, events.LiveDeliveryMetric+`_bucket{path="bus",le="60"}`), line
	}
	testwait.Until(t, "the created issue's events to be timed on the bus by the process that sent them", func() (string, bool) {
		for _, process := range []*dispatchProcess{writer, other} {
			if timed, line := measured(process); timed > 0 && line != "" {
				t.Logf("%g events timed; the outbox wrote: %s", timed, line)
				return line, true
			}
		}
		return fmt.Sprintf("no process has both; the writer's output:\n%s\nthe other's:\n%s", writer.Output.String(), other.Output.String()), false
	})
}
