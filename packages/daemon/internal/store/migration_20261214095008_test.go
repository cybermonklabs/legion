package store

import (
	"context"
	"testing"
)

// noMidPhaseStopVersion is the version of the migration this file tests.
const noMidPhaseStopVersion = 20261214095008

// 20261214095008 deletes the queued rows of the admission pass's mid-phase stop, which this
// release no longer makes: each phase_ended message and each supervise row whose op is
// retire_task. A supervise row of another op and a row of another kind queued beside them stay.
func TestTheNoMidPhaseStopMigrationDeletesTheStopsQueuedRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, noMidPhaseStopVersion-1)
	for _, row := range []struct{ kind, payload string }{
		{"phase_ended", `{"role":"tester","from":"testing","to":"awaiting_children","reason":"LEGION-209 (todo)"}`},
		{"supervise", `{"op":"retire_task","tree":"LEGION-208","role":"implementer","generation":1,"phase":"implementing","entry":3}`},
		{"supervise", `{"op":"start","tree":"LEGION-208","role":"implementer","generation":1,"phase":"implementing","entry":3}`},
		{"notice", `{"kind":"phase-finished"}`},
	} {
		if _, err := store.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, 'LEGION-208', $2::jsonb, 0, now(), '')`, row.kind, row.payload); err != nil {
			t.Fatalf("queue a %s row before the migration: %v", row.kind, err)
		}
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through %d: %v", noMidPhaseStopVersion, err)
	}
	var left []string
	rows, err := store.Pool().Query(ctx, `select kind || coalesce(' ' || (payload->>'op'), '') from outbox order by id`)
	if err != nil {
		t.Fatalf("read the outbox after the migration: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatalf("read an outbox row: %v", err)
		}
		left = append(left, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the outbox after the migration: %v", err)
	}
	if want := []string{"supervise start", "notice"}; len(left) != len(want) || left[0] != want[0] || left[1] != want[1] {
		t.Fatalf("the outbox after the migration = %v, want %v: the stop's two rows deleted and the rest kept", left, want)
	}
}
