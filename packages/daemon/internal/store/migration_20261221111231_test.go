package store

import (
	"slices"
	"strings"
	"testing"
)

func TestTheSiblingCloseMigrationRetiresOnlyBlindRows(t *testing.T) {
	t.Parallel()
	const version = 20261221111231
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	execAll(t, st, `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('task_pull_requests_close', 'LEGION-208', '{"generation": 1, "numbers": [44], "comment": "Merged in #42."}', 0, now(), ''),
		('task_pull_requests_close', 'LEGION-208', '{"generation": 1, "numbers": [45], "comment": "Merged in #123."}', 4, now() + interval '1 hour', 'retry'),
		('task_pull_requests_close', 'LEGION-208', '{"generation": 1, "numbers": [46], "comment": "Task t was removed from the plan."}', 0, now(), ''),
		('task_pull_requests_close', 'LEGION-208', '{"generation": 1, "numbers": [47], "comment": "Merged in #42. Extra text."}', 0, now(), ''),
		('dispatch_message', 'LEGION-208', '{"comment": "Merged in #42."}', 0, now(), '')`)
	const read = `select kind || ': ' || (payload ->> 'comment') from outbox order by id`
	want := []string{
		"task_pull_requests_close: Task t was removed from the plan.",
		"task_pull_requests_close: Merged in #42. Extra text.",
		"dispatch_message: Merged in #42.",
	}
	if got := rowsAsText(t, st, read); !slices.Equal(got, append([]string{
		"task_pull_requests_close: Merged in #42.",
		"task_pull_requests_close: Merged in #123.",
	}, want...)) {
		t.Fatalf("before the migration the close rows and controls = %q", got)
	}
	if applied := migrateThrough(t, st, version); applied != 1 {
		t.Fatalf("upgrade applied %d migrations, want 1", applied)
	}
	if got := rowsAsText(t, st, read); !slices.Equal(got, want) {
		t.Fatalf("after the migration the close rows and controls = %q, want %q", got, want)
	}
}

func TestTheSiblingCloseRollbackRefusesToDiscardRecovery(t *testing.T) {
	t.Parallel()
	const version = 20261221111231
	st := emptyStore(t)
	const refTable = `select coalesce(to_regclass('close_default_refs')::text, 'missing')`
	if got := rowsAsText(t, st, refTable); !slices.Equal(got, []string{"missing"}) {
		t.Fatalf("default-ref revision table on the old database: %q, want missing", got)
	}
	migrateThrough(t, st, version)
	if got := rowsAsText(t, st, refTable); !slices.Equal(got, []string{"close_default_refs"}) {
		t.Fatalf("default-ref revision table after upgrade: %q, want close_default_refs", got)
	}
	execAll(t, st, `insert into close_default_refs (repo, branch, revision) values ('acme/widgets', 'main', 3)`)
	execAll(t, st, `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('task_pull_requests_close', 'LEGION-208', '{"generation": 1, "numbers": [46], "comment": "Task t was removed from the plan."}', 0, now(), ''),
		('task_pull_requests_close', 'LEGION-208', '{"generation": 1, "sibling_heads": [{"number": 44}], "closing_head": {"number": 44}}', 0, now(), ''),
		('task_pull_requests_close', 'LEGION-208', '{"generation": 1, "sibling_done": true}', 0, now(), ''),
		('notice', 'LEGION-208', '{"kind": "close-unmerged-task-head"}', 0, now(), '')`)
	block := wayBackOf(t, version, "sibling pull request recovery")
	if err := runWayBack(t, st, block); err == nil || !strings.Contains(err.Error(), "settle all in-flight sibling pull request closes") {
		t.Fatalf("rollback with unresolved cleanup = %v, want the refusal to discard the checkpoint", err)
	}
	const read = `select kind || ': ' || coalesce(payload->>'comment', payload->>'kind', 'sibling') from outbox order by id`
	if got := rowsAsText(t, st, read); !slices.Equal(got, []string{
		"task_pull_requests_close: Task t was removed from the plan.",
		"task_pull_requests_close: sibling", "task_pull_requests_close: sibling", "notice: close-unmerged-task-head",
	}) {
		t.Fatalf("refused rollback changed the outbox: %q", got)
	}
	if got := rowsAsText(t, st, `select revision::text from close_default_refs`); !slices.Equal(got, []string{"3"}) {
		t.Fatalf("refused rollback changed the revision: %q", got)
	}
	execAll(t, st, `update outbox set payload = payload - 'closing_head' where payload ? 'closing_head'`)
	if err := runWayBack(t, st, block); err != nil {
		t.Fatalf("rollback after settling the close: %v", err)
	}
	if got := rowsAsText(t, st, read); !slices.Equal(got, []string{"task_pull_requests_close: Task t was removed from the plan."}) {
		t.Fatalf("rollback kept %q, want only the plan-removal close", got)
	}
	if got := rowsAsText(t, st, refTable); !slices.Equal(got, []string{"missing"}) {
		t.Fatalf("default-ref revision table after rollback: %q, want missing", got)
	}
}
