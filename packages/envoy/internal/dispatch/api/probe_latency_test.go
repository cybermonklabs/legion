package api

// PROBE (scratch ref only, never for the pull request): the time from an event's commit to the
// live event-stream relay delivering it, on the real clock and the relay's production settings,
// with and without an outbox beside the server, and with every update of an events row held open
// 300 ms (PROBE_SLOW_UPDATES=1) or not.

import (
	"context"
	"os"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const probeLatencyEvents = 100

func TestProbeLiveRelayLatency(t *testing.T) {
	hold := os.Getenv("PROBE_SLOW_UPDATES") != ""
	for _, arm := range []struct {
		name   string
		outbox bool
	}{{"no outbox", false}, {"outbox", true}} {
		t.Run(arm.name, func(t *testing.T) {
			handler, database, served := probeLatencyServer(t, arm.outbox)
			issue := createPlainIssue(t, handler, "TEST")
			if hold {
				probeLatencyHoldUpdates(t, database)
			}
			relay := served.eventRelay
			if relay.clock != nil || relay.coalesce != 0 || relay.gapFallback != 0 {
				t.Fatalf("probe: the relay is not on production's clock and settings")
			}
			var reads, unproven, held atomic.Int64
			relay.afterRead = func(_ int64, gap events.Gap) {
				reads.Add(1)
				switch gap {
				case events.GapUnproven:
					unproven.Add(1)
				case events.GapHeld:
					held.Add(1)
				}
			}
			subscription, _, _ := subscribeRelay(t, relay)
			receive := func(want int64) (got []int64) {
				t.Helper()
				deadline := time.After(30 * time.Second)
				for {
					select {
					case event, open := <-subscription:
						if !open {
							t.Fatalf("probe: the subscription ended waiting for %d", want)
						}
						got = append(got, event.Event.ID)
						if event.Event.ID >= want {
							return got
						}
					case <-deadline:
						t.Fatalf("probe: event %d did not arrive in 30 s (received %v)", want, got)
					}
				}
			}
			receive(seedEvents(t, database, issue, 1, 0)) // warm-up: the generation's first cursor and LISTEN
			reads.Store(0)
			unproven.Store(0)
			held.Store(0)
			var latencies []time.Duration
			var extra, skipped, late int
			for range probeLatencyEvents {
				start := time.Now()
				id := seedEvents(t, database, issue, 1, 0)
				got := receive(id)
				latencies = append(latencies, time.Since(start))
				extra += len(got) - 1 // an id received before the one committed: repeated or out of order
				if got[len(got)-1] != id {
					skipped++ // an id past the one committed arrived without it
				}
			}
			for _, latency := range latencies {
				if latency > 50*time.Millisecond {
					late++
				}
			}
			slices.Sort(latencies)
			at := func(p float64) time.Duration { return latencies[int(p*float64(len(latencies)-1))] }
			t.Logf("PROBE-LAT %s hold=%v n=%d p50=%v p90=%v p99=%v max=%v over50ms=%d reads=%d unproven=%d held=%d extra=%d skipped=%d",
				arm.name, hold, len(latencies), at(0.5).Round(time.Microsecond), at(0.9).Round(time.Microsecond), at(0.99).Round(time.Microsecond),
				latencies[len(latencies)-1].Round(time.Microsecond), late, reads.Load(), unproven.Load(), held.Load(), extra, skipped)
		})
	}
}

// probeLatencyHoldUpdates has every update of an events row in database's database sleep 300 ms
// after the row is written, so the update holds its transaction id and its lock on events that
// long. The probe itself updates no events row.
func probeLatencyHoldUpdates(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		create function probe_slow_event_update() returns trigger language plpgsql as $$
		begin
			perform pg_sleep(0.3);
			return null;
		end $$;
		create trigger probe_slow_event_update after update on events
			for each row execute function probe_slow_event_update();
	`); err != nil {
		t.Fatalf("probe: hold each update of events: %v", err)
	}
}
