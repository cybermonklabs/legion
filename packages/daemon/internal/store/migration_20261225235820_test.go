package store

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

const githubReadRowsVersion = 20261225235820

const githubReadRowsRelease = "the release whose daemon reads no GitHub to decide its workflow"

var githubReadRowsQueued = []string{
	`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('merge_queue_read', 'LEGION-1', '{"number":42,"head":"c0de"}', 0, now(), ''),
		('merge_queue_removal', 'LEGION-1', '{"number":42,"head":"c0de"}', 0, now(), ''),
		('conflict_confirm', 'LEGION-1', '{"number":42,"head":"c0de"}', 0, now(), ''),
		('close_read', 'LEGION-1', '{"generation":1}', 0, now(), ''),
		('close_wait_publish', 'LEGION-1', '{"generation":1}', 0, now(), ''),
		('merge_read', 'LEGION-1', '{"issue":"LEGION-1"}', 0, now(), ''),
		('forward_merge_read', 'LEGION-1', '{"id":"obs-1"}', 0, now(), ''),
		('task_attestation_read', 'LEGION-1', '{"generation":1,"task":"a"}', 0, now(), ''),
		('pull_request_link_read', 'LEGION-1', '{"repo":"acme/widgets","number":7}', 0, now(), ''),
		('pull_request_branch_read', 'LEGION-1', '{"generation":1}', 0, now(), ''),
		('notice', 'LEGION-1', '{"kind":"pr-merged"}', 0, now(), ''),
		('check_look', 'LEGION-1', '{"look":1}', 0, now(), '')`,
}

var githubReadRowsKept = []string{"check_look", "notice"}

const githubReadRowsKinds = `select kind from outbox order by kind`

const githubReadRowsShape = `select coalesce(to_regclass('review_assignments')::text, '-') || ' ' ||
	coalesce(to_regclass('submitted_reviews')::text, '-') || ' ' ||
	coalesce(to_regclass('blocker_merge_reads')::text, '-') || ' ' ||
	coalesce(to_regclass('blocker_merge_acceptances')::text, '-') || ' ' ||
	(select count(*) from information_schema.columns
		where table_schema = current_schema() and table_name = 'pull_requests' and column_name = 'forward_read')::text`

const githubReadRowsIndex = `select indexdef from pg_indexes where indexname = 'outbox_project_kind_due'`

func TestTheGitHubReadRowsAndTablesLeaveTheStore(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, githubReadRowsVersion-1)

	before := rowsAsText(t, store, githubReadRowsShape)
	if !reflect.DeepEqual(before, []string{"review_assignments submitted_reviews blocker_merge_reads blocker_merge_acceptances 1"}) {
		t.Fatalf("the four tables and the forward read before the migration = %q, want all of them; this test would pass while dropping none", before)
	}
	indexBefore := rowsAsText(t, store, githubReadRowsIndex)
	if len(indexBefore) != 1 || !slices.ContainsFunc(indexBefore, func(def string) bool { return strings.Contains(def, "task_attestation_read") }) {
		t.Fatalf("the due index before the migration = %q, want one naming task_attestation_read", indexBefore)
	}
	execAll(t, store, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-1', 'LEGION-1', 'LEGION', 'LEGION-1', 'admitted', 1, 'todo', 'U', 1)`)
	execAll(t, store, githubReadRowsQueued...)
	if got := rowsAsText(t, store, githubReadRowsKinds); len(got) != 12 {
		t.Fatalf("the outbox before the migration holds %d rows (%q), want the twelve seeded", len(got), got)
	}

	if applied := migrateThrough(t, store, githubReadRowsVersion); applied != 1 {
		t.Fatalf("migrate through the GitHub read rows applied %d migrations, want this one", applied)
	}
	if got := rowsAsText(t, store, githubReadRowsKinds); !reflect.DeepEqual(got, githubReadRowsKept) {
		t.Errorf("the outbox after the migration = %q, want %q: the ten deleted kinds go and the rest stay", got, githubReadRowsKept)
	}
	if got := rowsAsText(t, store, githubReadRowsShape); !reflect.DeepEqual(got, []string{"- - - - 0"}) {
		t.Errorf("the four tables and the forward read after the migration = %q, want none of them", got)
	}
	indexAfter := rowsAsText(t, store, githubReadRowsIndex)
	if len(indexAfter) != 1 || strings.Contains(indexAfter[0], "task_attestation_read") || strings.Contains(indexAfter[0], "issue_release") {
		t.Errorf("the due index after the migration = %q, want neither retired task_attestation_read nor issue_release", indexAfter)
	}
}

func TestTheGitHubReadRowsWayBackRestoresTheReleaseBefore(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, githubReadRowsVersion-1)
	fresh := schemaShape(t, store)
	if applied := migrateThrough(t, store, githubReadRowsVersion); applied != 1 {
		t.Fatalf("migrate through the GitHub read rows applied %d migrations, want this one", applied)
	}

	conn := openWayBackConn(t, store)
	block := wayBackOf(t, githubReadRowsVersion, githubReadRowsRelease)
	for run := 1; run <= 2; run++ {
		if _, err := conn.run(t, block, ""); err != nil {
			t.Fatalf("run %d of the way back: %v", run, err)
		}
		if got := timesRecorded(t, store, githubReadRowsVersion); got != 0 {
			t.Fatalf("after run %d of the way back schema_version holds %d rows of this migration, want none", run, got)
		}
	}
	if got := schemaShape(t, store); !reflect.DeepEqual(got, fresh) {
		extra, missing := shapeDiff(got, fresh)
		t.Fatalf("the schema after the way back differs from the release before: extra %q, missing %q", extra, missing)
	}

	if applied := migrateThrough(t, store, githubReadRowsVersion); applied != 1 {
		t.Fatalf("the roll forward applied %d migrations, want this one again", applied)
	}
	if got := rowsAsText(t, store, githubReadRowsShape); !reflect.DeepEqual(got, []string{"- - - - 0"}) {
		t.Errorf("the four tables and the forward read after the roll forward = %q, want none of them", got)
	}
}
