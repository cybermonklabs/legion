package api

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestEventStreamRelayLogsItsLagBehindTheHead checks what a generation's read logs as its lag behind
// the head (RelayLagMeasurement) while an event write holds a lower id open and a higher one
// commits: the relay's cursor stands below the held id, the head it reads is at or past the
// committed one, lag_ids is positive, and lag_ms is no more than the time since the write began to
// hold it, since it counts from the first read that fell behind and not from the age of the event
// the cursor stands on, which committed before the hold. Committing the held id returns lag_ids and
// lag_ms to zero.
// If this test fails because it is brittle, delete it.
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

	before := len(relayLagLines(logs))
	holdStart := time.Now()
	low, high, commitLow := appendOutOfOrder(t, database, events.NewBroker(), issue.Key, other.Key)
	held, heldAt := waitForRelayLine(t, logs, before, "a held writer below the head makes the relay's lag positive", func(line relayLagLine) bool {
		return line.lagIDs > 0
	})
	since := time.Since(holdStart).Milliseconds()
	if held.cursor >= low || held.newest < high || held.lagMs > since {
		t.Fatalf("with id %d held open and the head at %d, the relay logged cursor=%d newest=%d lag_ms=%d; want cursor below %d, newest at least %d and lag_ms at most the %d ms since the hold began",
			low, high, held.cursor, held.newest, held.lagMs, low, high, since)
	}
	t.Logf("with id %d held open and the head at %d, the relay logged lag_ids=%d lag_ms=%d cursor=%d", low, high, held.lagIDs, held.lagMs, held.cursor)

	// While the id is held every line reads a positive lag_ids (the head it has observed stands
	// above its cursor), so a zero line after the held one comes from a read after the commit.
	commitLow()
	waitForRelayLine(t, logs, heldAt+1, "the relay's lag returns to zero once the held id commits", func(line relayLagLine) bool {
		return line.lagIDs == 0 && line.lagMs == 0
	})
}

// TestEventStreamRelayLogsHowLongASlowReadTook checks read_ms: a page held open while the test
// commits ten events is a read at least as long as the hold, and the line that read logs says so.
// The hold is real time spent on real commits, not a sleep.
// If this test fails because it is brittle, delete it.
func TestEventStreamRelayLogsHowLongASlowReadTook(t *testing.T) {
	t.Parallel()
	logs, logger := serverLog()
	_, database, deps := newTestServer(t, testServerOptions{logger: logger})
	relay := newEventStreamRelay(directServer(deps), t.Context())
	relay.lagEvery = time.Nanosecond
	var armed atomic.Bool
	entered, release := make(chan time.Time, 1), make(chan struct{})
	relay.aroundPage = func() func() {
		if armed.CompareAndSwap(true, false) {
			entered <- time.Now()
			<-release
		}
		return nil
	}
	subscribeRelay(t, relay)

	// The relay's one read goroutine is held in this page, so no line is logged until the hold
	// ends, and the first line after the mark is the held read's.
	before := len(relayLagLines(logs))
	armed.Store(true)
	commitCadenceEvent(t, database)
	start := testwait.Receive(t, "the relay's page of the committed event", entered)
	for range 10 {
		commitCadenceEvent(t, database)
	}
	hold := time.Since(start).Milliseconds()
	close(release)
	if hold < 1 {
		t.Fatalf("the hold lasted %d ms, too short to tell a measured read from none", hold)
	}
	line, _ := waitForRelayLine(t, logs, before, fmt.Sprintf("a line whose read_ms covers the %d ms hold", hold), func(line relayLagLine) bool {
		return line.readMs >= hold
	})
	t.Logf("a page held %d ms logged read_ms=%d", hold, line.readMs)
}

// TestEventStreamRelayLagIsLoggedAtMostOnceASecond checks relayLagEvery: measurements at one
// moment, and one 999 ms later, log one line between them; the one a full second after the first
// logs the second. Without the limit each of the four would log.
func TestEventStreamRelayLagIsLoggedAtMostOnceASecond(t *testing.T) {
	t.Parallel()
	logs, logger := serverLog()
	_, _, deps := newTestServer(t, testServerOptions{logger: logger})
	relay := newEventStreamRelay(directServer(deps), t.Context())
	g := &relayGeneration{}
	now := time.Now()
	for _, move := range []time.Duration{0, 0, 999 * time.Millisecond, time.Millisecond} {
		now = now.Add(move)
		relay.measureLag(g, now, 0)
	}
	if got := strings.Count(logs.String(), RelayLagMeasurement); got != 2 {
		t.Fatalf("four measurements at +0, +0, +999 ms and +1 s logged %d lag lines, want 2:\n%s", got, logs.String())
	}
}

// relayLagLine is the fields of one RelayLagMeasurement line.
type relayLagLine struct{ lagMs, lagIDs, readMs, cursor, newest int64 }

var relayLagField = regexp.MustCompile(`\b(lag_ms|lag_ids|read_ms|cursor|newest)=(-?\d+)`)

// relayLagLines parses every RelayLagMeasurement line in logged, oldest first.
func relayLagLines(logged *logBuffer) []relayLagLine {
	var lines []relayLagLine
	for _, text := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
		if !strings.Contains(text, RelayLagMeasurement) {
			continue
		}
		var line relayLagLine
		for _, m := range relayLagField.FindAllStringSubmatch(text, -1) {
			value, _ := strconv.ParseInt(m[2], 10, 64)
			switch m[1] {
			case "lag_ms":
				line.lagMs = value
			case "lag_ids":
				line.lagIDs = value
			case "read_ms":
				line.readMs = value
			case "cursor":
				line.cursor = value
			case "newest":
				line.newest = value
			}
		}
		lines = append(lines, line)
	}
	return lines
}

// waitForRelayLine waits until a RelayLagMeasurement line at index after or later that the
// predicate accepts is in logged, and returns the newest such line and its index. Its one bound is
// the test binary's deadline (testwait.Until).
func waitForRelayLine(t *testing.T, logged *logBuffer, after int, what string, accept func(relayLagLine) bool) (relayLagLine, int) {
	t.Helper()
	var found relayLagLine
	at := -1
	testwait.Until(t, what, func() (string, bool) {
		lines := relayLagLines(logged)
		for i := len(lines) - 1; i >= after; i-- {
			if accept(lines[i]) {
				found, at = lines[i], i
				return "found", true
			}
		}
		return fmt.Sprintf("%d relay lag lines, %d after the mark, none accepted", len(lines), max(0, len(lines)-after)), false
	})
	return found, at
}
