package store

import (
	"maps"
	"strings"
	"testing"
)

const legacyPreparedJoinInputsVersion = 20261228153516

func TestLegacyPreparedJoinInputsMigration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dsn := emptyDatabase(t)
	migrateHotfixStore(t, dsn)
	st, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, sql, args...); err != nil {
			t.Fatalf("prepare the legacy join fixture: %v", err)
		}
	}

	const (
		issue = "LEGION-208"
		other = "LEGION-209"
		x     = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		y     = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		z     = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
		join  = "dddddddddddddddddddddddddddddddddddddddd"
	)
	exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, $1, 'LEGION', 'Review the inputs', 'testing', 2, 'in_progress', 'A', 1),
		       ($2, $2, 'LEGION', 'Review other inputs', 'testing', 2, 'in_progress', 'B', 1)`, issue, other)
	exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ($1, 1, 1, 'owner', 'old-plan', 'architect', now()),
		       ($1, 2, 1, 'owner', 'plan', 'architect', now()),
		       ($2, 2, 1, 'owner', 'other-plan', 'architect', now())`, issue, other)
	exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, branch, passed_head)
		values ($1, 1, 'a', 1, 'Earlier input.', 'done', 'old-a', $2),
		       ($1, 2, 'a', 1, 'First input.', 'done', 'topic/a', $2),
		       ($1, 2, 'b', 1, 'Second input.', 'done', '', $2),
		       ($1, 2, 'same-branch', 1, 'An input with an indistinguishable branch.', 'done', 'topic/a', $2),
		       ($3, 2, 'a', 1, 'Other input.', 'done', 'topic/a', $2)`, issue, x, other)

	task := func(issue string, generation int, id string, needs []string, saved map[string]string) {
		t.Helper()
		if saved == nil {
			saved = map[string]string{}
		}
		exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position,
			step_wait, step_wait_since, join_attempt, branch, needs, joined_inputs)
			values ($1, $2, $3, 1, 'Review the inputs.', 'running', 'step', 1, 'join', now(), 3, 'topic/' || $3, $4, $5::jsonb)`,
			issue, generation, id, needs, saved)
		exec(`insert into plan_steps (issue, generation, task, position, role, type)
			values ($1, $2, $3, 1, 'reviewer', 'review')`, issue, generation, id)
	}
	queued := 0
	queue := func(issue string, generation int, id string, attempt int, heads any) {
		t.Helper()
		payload := map[string]any{"generation": generation, "task": id, "attempt": attempt}
		if heads != nil {
			payload["heads"] = heads
		}
		exec(`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('task_branch', $1, $2::jsonb, 0, now(), '')`, issue, payload)
		queued++
	}

	one := []string{"a"}
	two := []string{"a", "b"}
	archiveY := map[string]string{"topic/a": y}
	archiveBoth := map[string]string{"topic/a": y, "legion/LEGION-208": z}
	savedX := map[string]string{"a": x}
	savedY := map[string]string{"a": y}
	savedBoth := map[string]string{"a": y, "b": z}
	withInherited := map[string]string{"a": x, "work:a": z, "ancestor": y}
	cases := []struct {
		id      string
		needs   []string
		saved   map[string]string
		archive []any
		outcome string
		want    map[string]string
	}{
		{"archived", two, nil, []any{map[string]string{"topic/a": y, "legion/LEGION-208": z, "topic/archived.join": join}}, "archived", savedBoth},
		{"early-checkpoint", two, nil, []any{archiveBoth}, "archived", savedBoth},
		{"snapshot-only", one, withInherited, nil, "", withInherited},
		{"no-heads", one, savedX, []any{nil}, "", savedX},
		{"agrees", one, savedY, []any{archiveY}, "", savedY},
		{"missing", one, nil, nil, "missing", nil},
		{"wrong-generation", one, nil, nil, "missing", nil},
		{"wrong-attempt", one, nil, nil, "missing", nil},
		{"wrong-issue", one, nil, nil, "missing", nil},
		{"wrong-project", one, nil, []any{archiveY}, "missing", nil},
		{"wrong-task", one, nil, nil, "missing", nil},
		{"duplicate-archive", one, savedY, []any{archiveY, archiveY}, "ambiguous", savedY},
		{"duplicate-branch", []string{"a", "same-branch"}, nil, []any{archiveY}, "ambiguous", nil},
		{"disagrees", one, savedX, []any{archiveY}, "contradictory", savedX},
		{"partial-archive", two, savedBoth, []any{archiveY}, "missing", savedBoth},
		{"saved-subset-without-archive", two, savedY, nil, "", savedY},
		{"saved-subset", two, savedY, []any{archiveBoth}, "", savedY},
		{"unknown-branch", one, nil, []any{map[string]string{"topic/a": y, "topic/foreign": z}}, "contradictory", nil},
		{"not-a-multi-input-join", one, nil, []any{map[string]string{"topic/a": y, "topic/not-a-multi-input-join.join": join}}, "contradictory", nil},
		{"invalid-join-head", two, nil, []any{map[string]string{"topic/a": y, "legion/LEGION-208": z, "topic/invalid-join-head.join": "short"}}, "contradictory", nil},
		{"upper-case", one, nil, []any{map[string]string{"topic/a": strings.ToUpper(y)}}, "contradictory", nil},
		{"zero-head", one, nil, []any{map[string]string{"topic/a": strings.Repeat("0", 40)}}, "contradictory", nil},
		{"non-object-heads", one, nil, []any{[]string{y}}, "contradictory", nil},
		{"already-settled", one, nil, []any{archiveY}, "", nil},
	}
	for _, tc := range cases {
		task(issue, 2, tc.id, tc.needs, tc.saved)
		for _, heads := range tc.archive {
			queue(issue, 2, tc.id, 3, heads)
		}
	}
	task(issue, 1, "wrong-generation", one, nil)
	task(other, 2, "wrong-issue", one, nil)
	task(issue, 2, "other-task", one, nil)
	queue(issue, 1, "wrong-generation", 3, map[string]string{"old-a": y})
	queue(issue, 2, "wrong-attempt", 2, archiveY)
	queue(other, 2, "wrong-issue", 3, archiveY)
	queue(issue, 2, "other-task", 3, archiveY)
	exec(`update plan_tasks set step_wait = '', step_wait_since = null where task = 'already-settled'`)

	migrateThrough(t, st, legacyPreparedJoinInputsVersion-1)
	var archived int
	if err := st.Pool().QueryRow(ctx, `select count(*) from task_branch_rows_removed where kind = 'task_branch'`).Scan(&archived); err != nil || archived != queued {
		t.Fatalf("the predecessor archived %d of %d queued task_branch rows: %v", archived, queued, err)
	}
	exec(`update task_branch_rows_removed set project = 'OTHER' where payload->>'task' = 'wrong-project'`)

	check := func(t *testing.T, issue string, generation int, id, wantOutcome string, wantInputs map[string]string) {
		t.Helper()
		var outcome string
		var inputs map[string]string
		err := st.Pool().QueryRow(ctx, `select legacy_join_evidence, joined_inputs from plan_tasks
			where issue = $1 and generation = $2 and task = $3`, issue, generation, id).Scan(&outcome, &inputs)
		if err != nil || outcome != wantOutcome || !maps.Equal(inputs, wantInputs) {
			t.Errorf("%s generation %d task %s has evidence %q and inputs %v (%v), want %q and %v",
				issue, generation, id, outcome, inputs, err, wantOutcome, wantInputs)
		}
	}
	migrateThrough(t, st, legacyPreparedJoinInputsVersion)
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) { check(t, issue, 2, tc.id, tc.outcome, tc.want) })
	}
	check(t, issue, 1, "wrong-generation", "", nil)
	check(t, other, 2, "wrong-issue", "archived", savedY)
	if got := rowsAsText(t, st, `select passed_head from plan_tasks where issue = 'LEGION-208' and generation = 2 and task = 'a'`); len(got) != 1 || got[0] != x {
		t.Fatalf("the dependency's passed head after conversion = %v, want %s", got, x)
	}

	exec(wayBackOf(t, legacyPreparedJoinInputsVersion, "legacy prepared join inputs"))
	if got := rowsAsText(t, st, `select column_name from information_schema.columns where table_schema = current_schema()
		and table_name = 'plan_tasks' and column_name = 'legacy_join_evidence'`); len(got) != 0 {
		t.Fatalf("the way back kept the outcome column: %v", got)
	}
	var retained map[string]string
	if err := st.Pool().QueryRow(ctx, `select joined_inputs from plan_tasks where issue = $1 and generation = 2 and task = 'archived'`, issue).Scan(&retained); err != nil || !maps.Equal(retained, savedBoth) {
		t.Fatalf("the way back left the durable inputs %v (%v), want %v", retained, err, savedBoth)
	}

	exec(`drop table task_branch_rows_removed`)
	migrateThrough(t, st, legacyPreparedJoinInputsVersion)
	check(t, issue, 2, "missing", "missing", nil)
	check(t, issue, 2, "snapshot-only", "", withInherited)
	check(t, issue, 2, "archived", "", savedBoth)
}
