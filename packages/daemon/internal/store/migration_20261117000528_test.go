package store

import (
	"context"
	"reflect"
	"testing"
)

const stepRecordKindVersion = 20261117000528

func TestTheRowsTheReleaseBeforeLeftComeWholeThroughTheStepRecordsKindList(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, stepRecordKindVersion-1)
	queueOnIssues(t, store, 300, []string{"role_holders_publish", "merge_queue_removal", "merge_queue_read", "update_ask", "supervise", "dispatch_status"})
	before := rowsAsText(t, store, pendingRows)
	if len(before) != 6 {
		t.Fatalf("the outbox holds %d rows before the migration, want the six pending rows of the release before", len(before))
	}
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the step record's kind: %v", err)
	}
	if after := rowsAsText(t, store, pendingRows); !reflect.DeepEqual(after, before) {
		t.Fatalf("the pending rows after the migration = %+v, want the release before's rows whole: %+v", after, before)
	}
}
