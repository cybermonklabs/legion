package store

import (
	"slices"
	"testing"
)

const daemonTaskWritesRemovedVersion = 20261224031636

func TestDaemonTaskWritesMigrationKeepsAttestationReadsAndLegacyWaits(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, daemonTaskWritesRemovedVersion-1)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, sql, args...); err != nil {
			t.Fatalf("apply migration fixture statement: %v", err)
		}
	}
	exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-208', 'LEGION-208', 'LEGION', 'A waiting task', 'testing', 1, 'in_progress', 'A', 1)`)
	exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ('LEGION-208', 1, 1, 'owner', 'artifact', 'legion-legion-legion-208-architect', now())`)
	exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position,
		step_wait, step_wait_since, join_attempt, join_unmerged, join_conflicts)
		values ('LEGION-208', 1, 'x', 1, 'Build the widget.', 'running', 'step', 1, 'join', now(), 3, false, array[]::text[]),
		       ('LEGION-208', 1, 'y', 1, 'Test the inputs.', 'running', 'step', 1, 'join', now(), 4, true, array['a'])`)
	exec(`insert into plan_steps (issue, generation, task, position, role, type)
		values ('LEGION-208', 1, 'x', 1, 'implementer', 'implementation'),
		       ('LEGION-208', 1, 'y', 1, 'tester', 'testing')`)
	exec(`insert into branch_refusals (issue, generation, row_id, branch_write, kind, reason, refused_at)
		values ('LEGION-208', 1, 1, 'create', 'forbidden', 'fixture refusal', now())`)
	exec(`insert into close_comments (key, issue, repo, number, body_digest, marker)
		values (repeat('a', 64), 'LEGION-208', 'acme/widgets', 1, repeat('b', 64), repeat('c', 16))`)
	for _, row := range []struct{ kind, payload string }{
		{"issue_branch", `{"generation":1}`},
		{"task_branch", `{"generation":1,"task":"x","attempt":3}`},
		{"task_branch", `{"generation":1,"task":"y","attempt":4}`},
		{"task_branch", `{"generation":1,"task":"x","attempt":2,"readAttestations":true,"attestationPosition":1,"attestationEntry":7}`},
		{"task_pull_requests_close", `{}`},
		{"task_copy_remove", `{}`},
		{"notice", `{"kind":"task-join-failed"}`},
		{"notice", `{"kind":"branch-refused"}`},
		{"notice", `{"kind":"base-merged"}`},
		{"notice", `{"kind":"task-stopped"}`},
	} {
		exec(`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, 'LEGION-208', $2::jsonb, 0, now(), '')`, row.kind, row.payload)
	}
	assertRows := func(sql string, want ...string) {
		t.Helper()
		if got := rowsAsText(t, st, sql); !slices.Equal(got, want) {
			t.Fatalf("%s = %v; want %v", sql, got, want)
		}
	}
	const outboxRows = `select kind || ':' || coalesce(payload->>'kind', concat_ws('/', payload->>'task', payload->>'attempt', payload->>'readAttestations', payload->>'attestationPosition', payload->>'attestationEntry'))
		from outbox where issue = 'LEGION-208' order by id`
	const waitRow = `select step_wait || ':' || join_attempt::text from plan_tasks where issue = 'LEGION-208' and task = 'x'`
	const deletedRows = `select o::text from outbox o where issue = 'LEGION-208' and (kind in ('issue_branch', 'task_pull_requests_close', 'task_copy_remove')
		or kind = 'task_branch' and payload->>'task' = 'x' and payload->>'readAttestations' is null
		or kind = 'notice' and payload->>'kind' in ('task-join-failed', 'branch-refused', 'base-merged')) order by id`
	const kept = `select count(*)::text from pg_tables where schemaname = current_schema() and tablename = 'daemon_task_writes_removed'`
	const treeFences = `select pg_get_triggerdef(oid) from pg_trigger
		where not tgisinternal and tgrelid in ('branch_refusals'::regclass, 'close_comments'::regclass)
		order by tgname`
	beforeFences := rowsAsText(t, st, treeFences)
	if len(beforeFences) != 4 {
		t.Fatalf("tree fences before the migration = %v, want the row and truncate fences on each table", beforeFences)
	}
	everyRow := []string{"issue_branch:", "task_branch:x/3", "task_branch:y/4", "task_branch:x/2/true/1/7", "task_pull_requests_close:", "task_copy_remove:",
		"notice:task-join-failed", "notice:branch-refused", "notice:base-merged", "notice:task-stopped"}
	assertRows(outboxRows, everyRow...)
	assertRows(waitRow, "join:3")
	beforeDeleted := rowsAsText(t, st, deletedRows)
	if len(beforeDeleted) != 7 {
		t.Fatalf("the fixture's rows this migration deletes = %v, want seven", beforeDeleted)
	}

	migrateThrough(t, st, daemonTaskWritesRemovedVersion)
	assertRows(outboxRows, "task_branch:y/4", "task_attestation_read:x/2/1/7", "notice:task-stopped")
	assertRows(waitRow, "join:3")
	assertRows(kept, "1")
	assertRows(`select (to_regclass('branch_refusals') is null and to_regclass('close_comments') is null)::text`, "true")
	assertRows(`select concat_ws(':', cardinality(join_conflicts), join_unmerged::text) from plan_tasks where task='y'`, "1:true")

	exec(wayBackOf(t, daemonTaskWritesRemovedVersion, "the release that stops writing git for tasks"))
	assertRows(outboxRows, everyRow...)
	assertRows(deletedRows, beforeDeleted...)
	assertRows(kept, "0")
	assertRows(waitRow, "join:3")
	assertRows(`select concat_ws(':', (select count(*) from branch_refusals), (select count(*) from close_comments))`, "0:0")
	assertRows(treeFences, beforeFences...)

	migrateThrough(t, st, daemonTaskWritesRemovedVersion)
	assertRows(outboxRows, "task_branch:y/4", "task_attestation_read:x/2/1/7", "notice:task-stopped")
	assertRows(waitRow, "join:3")
}
