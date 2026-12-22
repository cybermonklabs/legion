package store

import (
	"testing"
)

// messageKinds is every outbox kind a daemon message to an agent was queued under: the nine the
// carrier raises (internal/store/raises) and agent_message, which nothing writes any more.
var messageKinds = []string{"notice", "controller_notice", "role_message", "phase_ended", "hook_prompt",
	"update_ask", "merge_queue_removal", "merge_forward", "cap_prompt", "agent_message"}

// The outbox keeps no message: 20261222042658 refuses an outbox row of each message kind by its
// check outbox_keeps_no_message (SQLSTATE 23514), so no writer, however it reaches the table, can
// leave a message's words there. The control is a Dispatch status write, a row the outbox keeps,
// which the same database takes.
func TestTheOutboxRefusesARowOfEachMessageKind(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	for _, kind := range messageKinds {
		if err := queueRowOfKind(store, kind); !refusedBy(err, "23514", "outbox_keeps_no_message") {
			t.Errorf("an outbox row of kind %s: %v; want outbox_keeps_no_message to refuse it (23514)", kind, err)
		}
	}
	if err := queueRowOfKind(store, "dispatch_status"); err != nil {
		t.Errorf("control: a dispatch_status row: %v; want the outbox to keep it", err)
	}
}

// The check is not valid over the rows it found: an outbox row of a message kind that the release
// before queued stays after the migration, for the daemon's boot to carry once and delete, so the
// migration deletes no record. A row of the same kind written after the migration is refused.
func TestTheMessageRowsTheReleaseBeforeQueuedOutliveTheMigration(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	const version = 20261222042658
	migrateThrough(t, store, version-1)
	if err := queueRowOfKind(store, "notice"); err != nil {
		t.Fatalf("a notice row before the migration: %v; want it queued", err)
	}
	migrateThrough(t, store, version)
	if got := rowsAsText(t, store, `select count(*)::text from outbox where kind = 'notice'`); len(got) != 1 || got[0] != "1" {
		t.Fatalf("notice rows after the migration = %v, want the one the release before queued", got)
	}
	if err := queueRowOfKind(store, "notice"); !refusedBy(err, "23514", "outbox_keeps_no_message") {
		t.Fatalf("a notice row after the migration: %v; want outbox_keeps_no_message to refuse it (23514)", err)
	}
}
