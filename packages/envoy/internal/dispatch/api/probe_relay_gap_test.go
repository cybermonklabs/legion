package api

// PROBE (scratch ref only, never for the pull request): what holds the event horizon while a
// relay driven on a fake clock waits for its next event.

import (
	"context"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// probeGaps logs each read of relay that left a gap open, with the oldest event writer of the
// database open as that read returned (events.StallHolderSQL), read through pool, a pool the
// test counts nothing on. It logs a count of the reads and the gaps when the test ends.
func probeGaps(t *testing.T, relay *eventStreamRelay, pool horizontest.Querier) {
	t.Helper()
	var reads, unproven, held atomic.Int64
	relay.afterRead = func(safe int64, gap events.Gap) {
		reads.Add(1)
		if gap == events.GapNone {
			return
		}
		if gap == events.GapHeld {
			held.Add(1)
		} else {
			unproven.Add(1)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		var kind, state, application, database, query string
		var pid int32
		var started *time.Time
		err := pool.QueryRow(ctx, `select kind, pid, started, state, application_name, database, query from (`+
			events.StallHolderSQL+`) holder`).Scan(&kind, &pid, &started, &state, &application, &database, &query)
		t.Logf("PROBE-GAP %s: a read through %d left gap %d (1 unproven, 2 held); the oldest event writer as it returned: kind=%s pid=%d state=%s application=%q query=%q (read error %v)",
			t.Name(), safe, gap, kind, pid, state, application, query, err)
	}
	testcleanup.Add(t, func() {
		t.Logf("PROBE-READS %s: reads=%d unproven=%d held=%d", t.Name(), reads.Load(), unproven.Load(), held.Load())
	})
}

// probeSlowEventUpdates, when PROBE_SLOW_UPDATES is set, has every update of an events row in
// database's database sleep 300 ms after the row is written (an AFTER UPDATE row trigger), so an
// update holds its transaction id and its lock on events that long. The test itself updates no
// events row: only a writer beside the server does.
func probeSlowEventUpdates(t *testing.T, database *store.Store) {
	t.Helper()
	if os.Getenv("PROBE_SLOW_UPDATES") == "" {
		return
	}
	if _, err := database.Pool.Exec(context.Background(), `
		create function probe_slow_event_update() returns trigger language plpgsql as $$
		begin
			perform pg_sleep(0.3);
			return null;
		end $$;
		create trigger probe_slow_event_update after update on events
			for each row execute function probe_slow_event_update();
	`); err != nil {
		t.Fatalf("probe: slow each update of events: %v", err)
	}
	t.Logf("PROBE-SLOW %s: every update of an events row now holds its transaction 300 ms", t.Name())
}
