package api

// PROBE (scratch ref only, never for the pull request): every update of an events row in the
// NUL refusal test's database holds its transaction 300 ms, so the outbox's record of each event
// (an update of the event's row with the graph rows of what it reached, in one statement) commits
// 300 ms after it starts.

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func probeNulHoldRecords(t *testing.T, database *store.Store) {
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
	t.Logf("PROBE-NUL %s: every update of an events row now holds its transaction 300 ms", t.Name())
}
