package api

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheBulkIssueInsertQueuesTheOwnerRepairsItsTriggerQueues holds cutBulk.write's insert steps
// (cutBulkInsert), whose owner repairs stand in for meaning_vectors_issue_insert, to what that
// trigger queues: the same issues inserted on two databases, one with the trigger on and one
// through those steps, leave the same owner repairs. Before its issue exists, one window holds a
// vector and a model, one a vector and no model, one neither, and the fourth issue has no window,
// so only the first is queued. A fifth window, of an issue the bulk does not write, holds a vector
// and a model as well and is queued by neither, so a bulk whose repairs read every embedded window
// rather than its own issues' fails here.
func TestTheBulkIssueInsertQueuesTheOwnerRepairsItsTriggerQueues(t *testing.T) {
	t.Parallel()
	windows := []cutBulkStatement{
		{text: `insert into projects (key, name, default_assignee) values ('MVQ', 'Queue', 'alice')`},
		{text: `insert into embeddings (kind, id, text_snapshot, content_hash, model, embedding, embedded_at)
			values ('issue', 'MVQ-1', 'A window', 'v1', 'copy-model', ` + searchResultsVectorSQL("0", "1") + `, now()),
			       ('issue', 'MVQ-2', 'A window', 'v1', null, ` + searchResultsVectorSQL("0", "2") + `, now()),
			       ('issue', 'MVQ-3', 'A window', 'v1', null, null, null),
			       ('issue', 'MVQ-9', 'A window', 'v1', 'copy-model', ` + searchResultsVectorSQL("0", "9") + `, now())`},
		// The embedded window of an issue that does not exist yet queues its owner itself
		// (meaning_vectors_sync); only what the issues' insert queues is compared.
		{text: `delete from meaning_vectors_owner_repairs`},
	}
	const insert = `insert into issues (key, project_key, number, title, status, created_by, rank)
		select 'MVQ-' || n, 'MVQ', n, 'Issue ' || n, 'todo', '{"kind":"user","id":"alice"}', lpad(n::text, 12, '0')
		from generate_series(1, 4) n`
	const repairs = `select kind || ' ' || owner_id from meaning_vectors_owner_repairs order by kind, owner_id`

	withTrigger := storetest.Open(t)
	runCutBulk(t, withTrigger, "the windows and the issues, with the trigger on", append(slices.Clone(windows), cutBulkStatement{text: insert}))

	bulk := storetest.Open(t)
	runCutBulk(t, bulk, "the windows", windows)
	runCutBulk(t, bulk, "the issues, through cutBulk.write's insert", cutBulkInsert(cutBulkStatement{text: insert}, `array(select 'MVQ-' || n from generate_series(1, 4) n)`))

	want := distinctStrings(t, withTrigger, repairs)
	if got := distinctStrings(t, bulk, repairs); !slices.Equal(got, want) {
		t.Fatalf("the bulk queued %v where the trigger queues %v", got, want)
	}
	if wantQueued := []string{"issue MVQ-1"}; !slices.Equal(want, wantQueued) {
		t.Fatalf("the trigger queued %v, want %v: the fixture no longer holds the windows this test compares", want, wantQueued)
	}
}
