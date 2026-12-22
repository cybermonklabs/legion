package store

import (
	"reflect"
	"testing"
)

// stepRecordKindVersion is the version of the migration this file tests, so the test can migrate
// through everything before it whatever lands beside it.
const stepRecordKindVersion = 20261117000528

// 20261117000528 writes the outbox's kind check again whole, with the step record's kind, the row
// that writes one step of an issue onto Dispatch (record.StepRecord), added. The rows the release
// before it left pending — the role-holders publication and the merge-queue kinds its lists added
// among them, each on an issue and with a payload of its own — come through the upgrade whole: the
// same id, kind, issue, payload, attempts, due time and error. A list that left out the kind of one
// of them would fail the upgrade on that row (SQLSTATE 23514).
func TestTheRowsTheReleaseBeforeLeftComeWholeThroughTheStepRecordsKindList(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, stepRecordKindVersion-1)
	queueOnIssues(t, store, 300, []string{"role_holders_publish", "merge_queue_removal", "merge_queue_read", "update_ask", "supervise", "dispatch_status"})
	before := rowsAsText(t, store, pendingRows)
	if len(before) != 6 {
		t.Fatalf("the outbox holds %d rows before the migration, want the six pending rows of the release before", len(before))
	}
	migrateThrough(t, store, stepRecordKindVersion)
	if after := rowsAsText(t, store, pendingRows); !reflect.DeepEqual(after, before) {
		t.Fatalf("the pending rows after the migration = %+v, want the release before's rows whole: %+v", after, before)
	}
	// Later upgrades keep the old due time as the send floor of attempted future publications,
	// while making their local evaluation due. Compare that retained time, not next_at alone.
	if _, err := store.Migrate(t.Context()); err != nil {
		t.Fatalf("upgrade after the step record's kind: %v", err)
	}
	const pendingWithFloors = `select row(id, kind, issue, payload, attempts,
		coalesce(retry_after_at, next_at), last_error)::text from outbox order by id`
	if after := rowsAsText(t, store, pendingWithFloors); !reflect.DeepEqual(after, before) {
		t.Fatalf("the pending rows after later upgrades = %+v, want the release before's rows with due times retained as send floors: %+v", after, before)
	}
	var floored int
	if err := store.Pool().QueryRow(t.Context(), `select count(*) from outbox
		where kind in ('merge_queue_removal', 'update_ask') and retry_after_at > next_at and next_at <= now()`).
		Scan(&floored); err != nil {
		t.Fatal(err)
	}
	if floored != 2 {
		t.Fatalf("later upgrades made %d attempted future publications due with their send floors retained, want both", floored)
	}
}
