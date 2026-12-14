package store

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// workerPromptReasonVersion is the version of the migration this file tests, so the test can
// migrate through everything before it whatever lands beside it.
const (
	workerPromptReasonVersion   = 20261212200228
	workerPromptReasonMigration = "20261212200228_worker_prompt_reason.up.sql"
)

// 20261212200228 adds a delivery's prompt reason and the table of the sessions a release suspended.
// Its way back, the last paragraph of the migration's header (migrations.WayBack), deletes every
// queued worker_event row, drops both and deletes the migration's version row as one transaction,
// and runs again with no error; rolling forward makes both again. A queued row of a kind the
// release before knows (notice) comes through it whole, and the way back of
// 20261207062440_drop_outbox_kinds, which runs after it in a rollback past both and whose foreign
// key refuses a worker_event row (23503), then takes the outbox.
func TestTheWorkerPromptReasonMigrationsWayBackRunsTwice(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, workerPromptReasonVersion)
	queueOnIssues(t, store, 300, []string{string(record.OutboxKindWorkerEvent), "notice"})
	kept := rowsAsText(t, store, `select row(id, kind, issue, payload, attempts, next_at, last_error)::text from outbox
		where kind <> $1 order by id`, string(record.OutboxKindWorkerEvent))
	if len(kept) != 1 {
		t.Fatalf("the outbox holds %v besides its worker_event row, want the one notice row", kept)
	}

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
	if got := rowsAsText(t, store, pendingRows); !slices.Equal(got, kept) {
		t.Fatalf("the queued rows after the way back = %v, want every row but the worker_event one, whole: %v", got, kept)
	}
	if _, err := openWayBackConn(t, store).run(t, wayBackOf(t, dropOutboxKindsVersion, dropOutboxKindsRelease), ""); err != nil {
		t.Fatalf("the way back of 20261207062440 after this one: %v, want its foreign key to take the outbox", err)
	}
	migrateThrough(t, store, workerPromptReasonVersion)
	if got := rowsAsText(t, store, shape); !reflect.DeepEqual(got, []string{"issue_release_worker_sessions 1"}) {
		t.Fatalf("after the roll forward: table and prompt_reason column = %v, want both", got)
	}
}
