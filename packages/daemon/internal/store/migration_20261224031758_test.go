package store

import (
	"math"
	"slices"
	"strconv"
	"testing"
)

const taskPreparationRemovedVersion = 20261224031758

const legionV34Newest = 20261223125516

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
	exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state, running_kind, position,
			step_wait, step_wait_since, join_attempt, join_unmerged, join_conflicts)
		values ('LEGION-208', 1, 'input', 1, 'The input changes.', '{}', 'done', 'step', 2, '', null, 0, false, '{}'),
			('LEGION-208', 1, 'review', 1, 'Review the inputs.', array['input'], 'running', 'step', 1, 'join', now(), 3, true, array['input']),
			('LEGION-208', 1, 'deliver', 1, 'Merge the issue.', array['review'], 'waiting', '', 0, '', null, 0, false, '{}')`)
	exec(`insert into plan_steps (issue, generation, task, position, role, type)
		values ('LEGION-208', 1, 'input', 1, 'implementer', 'implementation'),
			('LEGION-208', 1, 'input', 2, 'reviewer', 'review'),
			('LEGION-208', 1, 'review', 1, 'critic', 'review'),
			('LEGION-208', 1, 'deliver', 1, 'implementer', 'implementation'),
			('LEGION-208', 1, 'deliver', 2, 'reviewer', 'review')`)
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
	const branches = `select o::text from outbox o where issue = 'LEGION-208' and kind = 'task_branch' order by id`
	const kept = `select count(*)::text from pg_tables where schemaname = current_schema() and tablename = 'task_branch_rows_removed'`
	assertRows := func(sql string, want ...string) {
		t.Helper()
		if got := rowsAsText(t, st, sql); !slices.Equal(got, want) {
			t.Fatalf("%s = %v; want %v", sql, got, want)
		}
	}
	assertRows(kinds, "task_branch", "task_branch", "task_attestation_read", "notice")
	beforeRead, beforeWait, beforeIndex := rowsAsText(t, st, read), rowsAsText(t, st, wait), rowsAsText(t, st, index)
	beforeBranches := rowsAsText(t, st, branches)
	if len(beforeRead) != 1 || len(beforeWait) != 1 || len(beforeIndex) != 1 || len(beforeBranches) != 2 {
		t.Fatalf("migration fixture did not find its read, wait, due index and two branch rows: %v, %v, %v, %v", beforeRead, beforeWait, beforeIndex, beforeBranches)
	}
	assertRows(indexKinds, "(t,t)")

	migrateThrough(t, st, taskPreparationRemovedVersion)
	assertRows(kinds, "task_attestation_read", "notice")
	assertRows(kept, "1")
	assertRows(read, beforeRead...)
	assertRows(wait, beforeWait...)
	assertRows(indexKinds, "(f,t)")

	exec(wayBackOf(t, taskPreparationRemovedVersion, "the release that removes daemon task preparation"))
	assertRows(index, beforeIndex...)
	assertRows(kinds, "task_branch", "task_branch", "task_attestation_read", "notice")
	assertRows(branches, beforeBranches...)
	assertRows(kept, "0")
	assertRows(read, beforeRead...)
	assertRows(wait, beforeWait...)

	migrateThrough(t, st, taskPreparationRemovedVersion)
	assertRows(indexKinds, "(f,t)")
	assertRows(kinds, "task_attestation_read", "notice")
	assertRows(read, beforeRead...)
	assertRows(wait, beforeWait...)
}

func TestTaskCutoverUpgradesAnUnstartedCheckOnlyPlan(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, taskPreparationRemovedVersion-2)
	if _, err := st.Pool().Exec(ctx, `
		insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-208', 'LEGION-208', 'LEGION', 'Check published work', 'testing', 1, 'in_progress', 'A', 1);
		insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ('LEGION-208', 1, 1, 'owner', 'artifact', 'legion-legion-legion-208-architect', now());
		insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state, running_kind, position)
		values ('LEGION-208', 1, 'check', 1, 'Read the published results.', '{}', 'waiting', '', 0);
		insert into plan_steps (issue, generation, task, position, role, type)
		values ('LEGION-208', 1, 'check', 1, 'tester', 'testing');
	`); err != nil {
		t.Fatalf("seed the standing check-only plan: %v", err)
	}
	if applied, err := st.Migrate(ctx); err != nil || applied == 0 {
		t.Fatalf("upgrade the check-only plan with no implementer: applied %d migrations, error %v", applied, err)
	}
	read := func() string {
		t.Helper()
		var id string
		var count int
		var role, task string
		if err := st.Pool().QueryRow(ctx, `
			select import_id::text, jsonb_array_length(tasks), tasks->0->>'role', tasks->0->>'id'
			from task_workflow_imports where issue = 'LEGION-208'
		`).Scan(&id, &count, &role, &task); err != nil {
			t.Fatalf("read the converted check-only plan: %v", err)
		}
		if id == "" || count != 1 || role != "tester" || task != "check" {
			t.Fatalf("conversion produced %d tasks, first %s (%s), import %s; want precisely the original tester", count, task, role, id)
		}
		return id
	}
	initial := read()
	if applied, err := st.Migrate(ctx); err != nil || applied != 0 {
		t.Fatalf("repeat the check-only plan upgrade: applied %d migrations, error %v", applied, err)
	}
	if again := read(); again != initial {
		t.Fatalf("the next boot changed the import identifier from %s to %s", initial, again)
	}
}

func TestTheTaskPreparationWayBackRunsOnAStoreThatKeptNoBranchRows(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, taskPreparationRemovedVersion)
	if _, err := st.Pool().Exec(t.Context(), `drop table task_branch_rows_removed`); err != nil {
		t.Fatalf("leave the store as an earlier text of the migration left it: %v", err)
	}
	if _, err := st.Pool().Exec(t.Context(), wayBackOf(t, taskPreparationRemovedVersion, "the release that removes daemon task preparation")); err != nil {
		t.Fatalf("the way back on a store with no kept branch rows: %v", err)
	}
	const named = `select (position('''task_branch''' in pg_get_indexdef('outbox_project_kind_due'::regclass)) > 0)::text`
	if got := rowsAsText(t, st, named); !slices.Equal(got, []string{"true"}) {
		t.Fatalf("the due index after the way back names task_branch: %q, want true", got)
	}
	if got := rowsAsText(t, st, `select count(*)::text from schema_version where version = 20261224031758`); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("the migration's version rows after the way back = %q, want none", got)
	}
}

func TestEachNewOutboxColumnIsInTheKeptRowsToo(t *testing.T) {
	t.Parallel()
	const before = 20270101030455
	st := emptyStore(t)
	columns := func(table string) []string {
		t.Helper()
		return rowsAsText(t, st, `select column_name from information_schema.columns
			where table_schema = current_schema() and table_name = '`+table+`' and is_generated = 'NEVER'
				and not (is_identity = 'YES' and identity_generation = 'ALWAYS') order by column_name`)
	}
	migrateThrough(t, st, before)
	known := columns("outbox")
	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	now := columns("outbox")
	if len(known) == 0 || !slices.Contains(now, "first_reading") {
		t.Fatalf("read the columns %q before and %q now; want both and first_reading now", known, now)
	}
	for _, table := range []string{"daemon_task_writes_removed", "task_branch_rows_removed"} {
		kept := columns(table)
		if len(kept) == 0 {
			t.Fatalf("read no column of %s", table)
		}
		for _, column := range now {
			if !slices.Contains(known, column) && !slices.Contains(kept, column) {
				t.Errorf("outbox has the new column %s and %s has not: an earlier release's way back copies every column of outbox from it and fails", column, table)
			}
		}
	}
}

func TestALegionV34StoreWithAnUnpreparedTaskMigratesAndKeepsItsPlan(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, legionV34Newest)
	const key = "OSSV-1424"
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, $1, 'OSSV', 'Cut over to the new prover', 'implementing', 1, 'in_progress', 'A', 1)`, key)
	exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ($1, 1, 3, 'owner', 'plan-doc', 'legion-ossv-ossv-1424-architect', now())`, key)
	inputs := []string{"a", "b", "c", "d", "e"}
	for i, input := range inputs {
		suffix := ""
		if i > 0 {
			suffix = "-" + strconv.Itoa(i+1)
		}
		exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state)
			values ($1, 1, $2, 3, 'Port one part.', '{}', 'waiting')`, key, input)
		exec(`insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent)
			values ($1, 1, $2, 1, 'implementer', 'implementation', '', $3), ($1, 1, $2, 2, 'reviewer', 'review', '', $4)`,
			key, input, "implementer"+suffix, "reviewer"+suffix)
	}
	exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state)
		values ($1, 1, 'cutover', 3, 'Cut over to the ported parts.', $2, 'waiting')`, key, inputs)
	exec(`insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent)
		values ($1, 1, 'cutover', 1, 'tester', 'testing', '', 'tester'), ($1, 1, 'cutover', 2, 'reviewer', 'review', '', 'reviewer-6'),
			($1, 1, 'cutover', 3, 'acceptance', 'review', 'owner', '')`, key)

	roles, tasks := "plan_steps", "plan_tasks"
	snapshot := func() []string {
		return slices.Concat(
			rowsAsText(t, st, `select row(task, position, role, type, agent_key, agent, together)::text from `+roles+` where issue = $1 order by task, position`, key),
			rowsAsText(t, st, `select row(task, plan_version, needs, state, running_kind, position)::text from `+tasks+` where issue = $1 order by task`, key),
			rowsAsText(t, st, `select row(generation, version, source, artifact_id)::text from issue_plans where issue = $1`, key),
			rowsAsText(t, st, `select payload::text from outbox where issue = $1 order by id`, key))
	}
	before := snapshot()
	if len(before) != 13+6+1 {
		t.Fatalf("the seeded rows = %q, want the 13 steps, the 6 tasks and the one plan of OSSV-1424's shape", before)
	}

	newer := len(migrationsThrough(t, math.MaxInt)) - len(migrationsThrough(t, legionV34Newest))
	if applied, err := st.Migrate(ctx); err != nil || applied != newer {
		t.Fatalf("the first boot on legion-v34.1.0's store applied %d migrations, error %v; want all %d newer ones", applied, err, newer)
	}
	roles, tasks = "retained_roles", "retained_tasks"
	if after := snapshot(); !slices.Equal(after, before) {
		t.Fatalf("the rows of OSSV-1424 after the first boot = %q, want them as legion-v34.1.0 left them, %q", after, before)
	}
	if applied, err := st.Migrate(ctx); err != nil || applied != 0 {
		t.Fatalf("the second boot applied %d migrations, error %v; want none", applied, err)
	}
	if after := snapshot(); !slices.Equal(after, before) {
		t.Fatalf("the rows of OSSV-1424 after the second boot = %q, want them as legion-v34.1.0 left them, %q", after, before)
	}
}
