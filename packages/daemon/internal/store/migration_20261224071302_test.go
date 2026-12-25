package store

import (
	"context"
	"slices"
	"testing"
)

const boardWakesRemovedVersion = 20261224071302

const boardWakesRemovedRelease = "the release that queues no board wake to the controller"

func TestTheBoardWakesQueuedForTheControllerGoAndOtherRowsStay(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, boardWakesRemovedVersion-1)
	queue := func(kind, issue, payload, nextAt string) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, $2, $3::jsonb, 0, $4::timestamptz, '')`, kind, issue, payload, nextAt); err != nil {
			t.Fatalf("queue a %s row %s: %v", kind, payload, err)
		}
	}
	queueTheReleaseBeforesWakes := func() {
		t.Helper()
		queue("controller_notice", "LEGION", `{"kind": "tick"}`, "2026-12-24T00:00:00Z")
		queue("controller_notice", "LEGION-1", `{"kind": "triage"}`, "2026-12-24T00:00:00Z")
		queue("controller_notice", "LEGION-2", `{"kind": "todo"}`, "2100-01-01T00:00:00Z")
		queue("controller_notice", "LEGION-3", `{"kind": "slot-free"}`, "2026-12-24T00:00:00Z")
		queue("controller_notice", "LEGION", `{"kind": "project-paused"}`, "2026-12-24T00:00:00Z")
		queue("controller_notice", "OTHER", `{"kind": "project-resumed"}`, "2026-12-24T00:00:00Z")
		queue("controller_notice", "LEGION-4", `{"kind": "tree-stalled", "reason": "the tree has not moved"}`, "2026-12-24T00:00:00Z")
		queue("controller_notice", "LEGION-5", `{"kind": "worker-died", "role": "architect"}`, "2026-12-24T00:00:00Z")
	}
	queueTheReleaseBeforesWakes()
	queue("controller_notice", "LEGION-4", `{"kind": "session-store-fault", "reason": "the store could not be read"}`, "2026-12-24T00:00:00Z")
	queue("notice", "LEGION-5", `{"kind": "worker-died", "role": "implementer", "reason": "the implementer died"}`, "2026-12-24T00:00:00Z")
	queue("notice", "LEGION-6", `{"kind": "child-closed", "role": "architect", "reason": "LEGION-7 is done"}`, "2026-12-24T00:00:00Z")
	const queued = `select kind || ' ' || issue || ' ' || (payload->>'kind') from outbox order by id`
	kept := []string{"controller_notice LEGION-4 session-store-fault", "notice LEGION-5 worker-died", "notice LEGION-6 child-closed"}

	migrateThrough(t, store, boardWakesRemovedVersion)
	if got := rowsAsText(t, store, queued); !slices.Equal(got, kept) {
		t.Fatalf("the queued rows after the migration = %q, want %q: every board wake gone, every other row kept", got, kept)
	}

	if _, err := store.Pool().Exec(ctx, wayBackOf(t, boardWakesRemovedVersion, boardWakesRemovedRelease)); err != nil {
		t.Fatalf("run the way back of %s: %v", boardWakesRemovedRelease, err)
	}
	const version = `select count(*)::text from schema_version where version = 20261224071302`
	if got := rowsAsText(t, store, version); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("after the way back the version row = %v, want none", got)
	}
	queueTheReleaseBeforesWakes()
	migrateThrough(t, store, boardWakesRemovedVersion)
	if got := rowsAsText(t, store, queued); !slices.Equal(got, kept) {
		t.Fatalf("the queued rows after the roll-forward = %q, want %q: the wakes the release before queued gone again", got, kept)
	}
}
