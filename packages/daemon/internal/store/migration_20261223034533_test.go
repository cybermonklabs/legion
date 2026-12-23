package store

import (
	"slices"
	"testing"
)

const taskPreparationRemovedVersion = 20261223034533

func TestTaskPreparationMigrationKeepsAncestryReadsAndRecoverableWaits(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, taskPreparationRemovedVersion-1)
	exec := func(sql string) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-208', 'LEGION-208', 'LEGION', 'A waiting task', 'testing', 1, 'in_progress', 'A', 1)`)
	exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ('LEGION-208', 1, 1, 'owner', 'artifact', 'legion-legion-legion-208-architect', now())`)
	exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position,
			step_wait, step_wait_since, join_attempt, join_unmerged, join_conflicts)
		values ('LEGION-208', 1, 'review', 1, 'Review the inputs.', 'running', 'step', 1, 'join', now(), 3, true, array['input'])`)
	exec(`insert into plan_steps (issue, generation, task, position, role, type)
		values ('LEGION-208', 1, 'review', 1, 'critic', 'review')`)
	exec(`insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token, lease_until) values
		('task_branch', 'LEGION-208', '{"generation":1,"task":"review","attempt":3,"heads":{"input":"0123456789abcdef0123456789abcdef01234567"}}', 2, now(), 'will retry', 'writer-lease', now() + interval '1 minute'),
		('task_branch', 'LEGION-208', '{"generation":1,"task":"removed","attempt":2}', 0, now(), '', '', null),
		('task_attestation_read', 'LEGION-208', '{"generation":1,"task":"review","attempt":2,"attestationPosition":1,"attestationEntry":7}', 3, now(), 'read retry', 'reader-lease', now() + interval '1 minute'),
		('notice', 'LEGION-208', '{"kind":"task-stopped"}', 0, now(), '', '', null)`)

	const kinds = `select kind from outbox where issue = 'LEGION-208' order by id`
	const read = `select row(id, payload, attempts, next_at, last_error, lease_token, lease_until)::text
		from outbox where issue = 'LEGION-208' and kind = 'task_attestation_read'`
	const wait = `select row(step_wait, step_wait_since, join_attempt, join_unmerged, join_conflicts)::text
		from plan_tasks where issue = 'LEGION-208' and task = 'review'`
	const indexKinds = `select row(position('''task_branch''' in pg_get_indexdef('outbox_project_kind_due'::regclass)) > 0,
		position('''task_attestation_read''' in pg_get_indexdef('outbox_project_kind_due'::regclass)) > 0)::text`
	const index = `select pg_get_indexdef('outbox_project_kind_due'::regclass)`
	assertRows := func(sql string, want ...string) {
		t.Helper()
		if got := rowsAsText(t, st, sql); !slices.Equal(got, want) {
			t.Fatalf("%s = %v; want %v", sql, got, want)
		}
	}
	assertRows(kinds, "task_branch", "task_branch", "task_attestation_read", "notice")
	beforeRead, beforeWait, beforeIndex := rowsAsText(t, st, read), rowsAsText(t, st, wait), rowsAsText(t, st, index)
	if len(beforeRead) != 1 || len(beforeWait) != 1 || len(beforeIndex) != 1 {
		t.Fatalf("migration fixture did not find its read, wait and due index: %v, %v, %v", beforeRead, beforeWait, beforeIndex)
	}
	assertRows(indexKinds, "(t,t)")

	migrateThrough(t, st, taskPreparationRemovedVersion)
	assertRows(kinds, "task_attestation_read", "notice")
	assertRows(read, beforeRead...)
	assertRows(wait, beforeWait...)
	assertRows(indexKinds, "(f,t)")

	exec(wayBackOf(t, taskPreparationRemovedVersion, "the release that removes daemon task preparation"))
	assertRows(index, beforeIndex...)
	assertRows(kinds, "task_attestation_read", "notice")
	assertRows(read, beforeRead...)
	assertRows(wait, beforeWait...)

	migrateThrough(t, st, taskPreparationRemovedVersion)
	assertRows(indexKinds, "(f,t)")
	assertRows(kinds, "task_attestation_read", "notice")
	assertRows(read, beforeRead...)
	assertRows(wait, beforeWait...)
}
