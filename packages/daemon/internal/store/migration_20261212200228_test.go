package store

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

// workerPromptReasonVersion is the version of the migration this file tests, so the test can
// migrate through everything before it whatever lands beside it.
const (
	workerPromptReasonVersion   = 20261212200228
	workerPromptReasonMigration = "20261212200228_worker_prompt_reason.up.sql"
)

// 20261212200228 adds a delivery's prompt reason and the table of the sessions a release suspended.
// Its way back, the last paragraph of the migration's header (migrations.WayBack), drops both and
// deletes the migration's version row as one transaction, and runs again with no error; rolling
// forward makes both again.
func TestTheWorkerPromptReasonMigrationsWayBackRunsTwice(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, workerPromptReasonVersion)

	const shape = `select coalesce(to_regclass('issue_release_worker_sessions')::text, '<none>') || ' ' ||
		(select count(*)::text from information_schema.columns
			where table_name = 'pending_task_deliveries' and column_name = 'prompt_reason')`
	if got := rowsAsText(t, store, shape); !reflect.DeepEqual(got, []string{"issue_release_worker_sessions 1"}) {
		t.Fatalf("after %s: table and prompt_reason column = %v, want both", workerPromptReasonMigration, got)
	}
	block := wayBackOf(t, workerPromptReasonVersion, "the release that publishes worker events")
	lines := strings.Split(block, "\n")
	if lines[0] != "begin;" || lines[len(lines)-1] != "commit;" {
		t.Fatalf("the way back of %s is %q, want one transaction between begin; and commit;", workerPromptReasonMigration, block)
	}
	for run := 1; run <= 2; run++ {
		if _, err := store.Pool().Exec(ctx, block); err != nil {
			t.Fatalf("run %d of the way back: %v", run, err)
		}
	}
	if got := rowsAsText(t, store, shape); !reflect.DeepEqual(got, []string{"<none> 0"}) {
		t.Fatalf("after the way back: table and prompt_reason column = %v, want neither", got)
	}
	const versionQuery = `select count(*)::text from schema_version where version = 20261212200228`
	if got := rowsAsText(t, store, versionQuery); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("version rows after the way back = %v, want none", got)
	}
	migrateThrough(t, store, workerPromptReasonVersion)
	if got := rowsAsText(t, store, shape); !reflect.DeepEqual(got, []string{"issue_release_worker_sessions 1"}) {
		t.Fatalf("after the roll forward: table and prompt_reason column = %v, want both", got)
	}
}
