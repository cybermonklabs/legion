package api

import (
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestEventStreamRelayLogsItsLagBehindTheHead checks that a generation's read logs its lag behind
// the head (RelayLagMeasurement), that an event write holding a lower id open while a higher one
// commits makes the relay's lag_ids positive (its cursor cannot pass the held id, so it sits below
// the committed head), and that committing the held id returns the lag to zero. The held writer is
// the control: with every committed id final the relay publishes up to the head and lag_ids is
// zero, so a line showing a positive lag_ids can come only from the open write holding the horizon
// back.
func TestEventStreamRelayLogsItsLagBehindTheHead(t *testing.T) {
	t.Parallel()
	logs, logger := serverLog()
	handler, database, deps := newTestServer(t, testServerOptions{logger: logger})
	issue := createInteractionIssue(t, handler, "TEST", "Issue", "A spec")
	other := createInteractionIssue(t, handler, "OTHER", "Other issue", "A spec")
	// Let the setup's own events settle, so once the relay starts nothing but this test's writes
	// notifies it (as TestEventStreamRelayClosesAHeldGapOnTheHoldersCommitNotification explains).
	awaitNoSettlementPending(t, database)

	relay := newEventStreamRelay(directServer(deps), t.Context())
	// Below the span between the relay's reads, so each read logs rather than one a second.
	relay.lagEvery = time.Nanosecond
	subscribeRelay(t, relay)

	// A write holds a lower id open while a higher id commits. The relay, woken by the higher id's
	// commit, reads a safe horizon capped below the held id, so its cursor stays below the
	// committed head and its lag is positive.
	low, high, commitLow := appendOutOfOrder(t, database, events.NewBroker(), issue.Key, other.Key)
	held := waitForRelayLag(t, logs, "a held writer below the head makes the relay's lag positive", func(ids int64) bool { return ids > 0 })
	t.Logf("with id %d held open and the head at %d, the relay's lag_ids was %d", low, high, held)

	// The held id commits; the relay publishes up to the head, so its lag returns to zero.
	commitLow()
	waitForRelayLag(t, logs, "the relay's lag returns to zero once the held id commits", func(ids int64) bool { return ids == 0 })
}

var relayLagLine = regexp.MustCompile(`lag_ids=(-?\d+)`)

// waitForRelayLag waits until the newest RelayLagMeasurement line in logged has a lag_ids the
// predicate accepts, and returns it. It fails the test if the deadline passes while the newest
// line's lag_ids is one the predicate rejects, or none has been logged.
func waitForRelayLag(t *testing.T, logged *logBuffer, what string, accept func(ids int64) bool) int64 {
	t.Helper()
	var newest int64
	testwait.Until(t, what, func() (string, bool) {
		latest, found := "", false
		for _, line := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
			if m := relayLagLine.FindStringSubmatch(line); strings.Contains(line, RelayLagMeasurement) && m != nil {
				latest = m[1]
				found = true
			}
		}
		if !found {
			return "no relay lag measurement yet", false
		}
		newest, _ = strconv.ParseInt(latest, 10, 64)
		return "newest lag_ids=" + latest, accept(newest)
	})
	return newest
}
