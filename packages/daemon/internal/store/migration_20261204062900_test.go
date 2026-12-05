package store

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// joinWaitVersion is the version of the migration this file tests, so the test can migrate through
// everything before it whatever lands beside it.
const joinWaitVersion = 20261204062900

// joinWaitRelease names the release whose way back the migration's header carries, as a failure to
// read that block names it.
const joinWaitRelease = "the release whose step waits for the join of its task's needs"

// joinWaitStands is where each task of LEGION-208 stands, as text in task id order, by the columns
// the release before reads: its state, its place, its pass and its step's wait.
const joinWaitStands = `select task || ' ' || state || ' at ' || running_kind || ' ' || position::text || ', pass ' || pass::text ||
	', waits for ' || quote_literal(step_wait) from plan_tasks where issue = 'LEGION-208' order by task`

// joinWaitJoins is what each task of LEGION-208 holds of its joins, as text in task id order: the
// attempt of its join and whether its join branch did not merge into its branch.
const joinWaitJoins = `select task || ' attempt ' || join_attempt::text || ', unmerged ' || join_unmerged::text
	from plan_tasks where issue = 'LEGION-208' order by task`

// joinWaitOutbox is each task_branch row and each notice of LEGION-208 as text in the order they
// were queued: the kind, the notice's kind, the task and whether the payload holds the key attempt.
const joinWaitOutbox = `select kind || ' ' || coalesce(payload->>'kind', coalesce(payload->>'task', '')) || ' ' || (payload ? 'attempt')::text
	from outbox where issue = 'LEGION-208' and kind in ('task_branch', 'notice') order by id`

// 20261204062900 lets the step at a running task's place wait for the join of its task's needs,
// counts the attempts of that join, and says whether a task's join branch merged into its branch.
// The database is one the release before wrote, migrated through every version below this one (the
// newest of them 20261204000300_delivery_branch), with a plan written in that release's columns by
// plain SQL: join_attempt is unknown before the migration, which is what shows the fixture is the
// old shape. No release before this one waited for a join, so each task the migration finds,
// running, held and stopped alike, keeps where it stands and reads no attempt and no unmerged join.
// A task as the release before 20261204000200_step_wait writes it (releaseBeforesTask), whose
// PutPlan names neither column, is still written after the migration, and reads the same. The
// store takes the wait for a join with its moment, and refuses it with none and a wait of no kind.
// The way back the migration's header gives, run after task a's step waited for its join, attempt
// 2, with a task_branch row that carries the attempt and a task-join-failed notice beside a notice
// of another kind, takes the attempt off the row and deletes the notice of that kind alone, ends
// the wait for the join and leaves the wait for an agent, drops the two columns and deletes the
// version row, which leaves each task where it stood and takes the word `join` off the check
// again, so the roll forward adds the columns again with no join waited for. The way back runs
// again with no error, as each project's session of a rollback runs it: with step_wait gone, as
// the way back of 20261204000200 leaves the table, and with plan_tasks gone, which the way back of
// 20261117034837 drops.
//
// The fault it catches is a way back that keeps its version row, which leaves the roll forward
// nothing to add the columns with (its control: the way back without the delete of the version row,
// under which the columns are not there after the roll forward and the assertion of them fails).
func TestMigrationJoinWaitLeavesEveryTaskWithNoJoinAndItsWayBackDropsTheColumns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, joinWaitVersion-1)
	exec := func(sql string, args ...any) error {
		_, err := st.Pool().Exec(ctx, sql, args...)
		return err
	}
	if err := exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ('LEGION-208', 1, 1, 'owner', 'artifact', 'legion-legion-legion-208-architect', now())`); err != nil {
		t.Fatalf("record the plan of LEGION-208 before the migration: %v", err)
	}
	for _, task := range []struct {
		id, state, hold string
		position        int
	}{
		{"a", "running", "", 2},
		{"b", "held", "escalated", 1},
		{"c", "stopped", "", 1},
	} {
		if err := exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, hold_reason, running_kind, position, pass)
			values ('LEGION-208', 1, $1, 1, 'Build the widget.', $2, $3, 'step', $4, 3)`, task.id, task.state, task.hold, task.position); err != nil {
			t.Fatalf("record task %s of LEGION-208 before the migration: %v", task.id, err)
		}
	}
	if err := exec("update plan_tasks set join_attempt = 0"); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("update plan_tasks set join_attempt before the migration = %v, want the column unknown: the fixture is not the old shape", err)
	}
	standsBefore := rowsAsText(t, st, joinWaitStands)

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the join wait: %v", err)
	}
	if got := rowsAsText(t, st, joinWaitStands); !slices.Equal(got, standsBefore) {
		t.Fatalf("the tasks after the migration stand %v, want %v, where they stood", got, standsBefore)
	}
	if err := exec(releaseBeforesTask, "d"); err != nil {
		t.Fatalf("the write of task d of the release before 20261204000200 after the migration = %v, want it written: a database an earlier release shares takes its write", err)
	}
	noJoin := []string{"a attempt 0, unmerged false", "b attempt 0, unmerged false", "c attempt 0, unmerged false", "d attempt 0, unmerged false"}
	if got := rowsAsText(t, st, joinWaitJoins); !slices.Equal(got, noJoin) {
		t.Fatalf("the joins after the migration = %v, want %v: no release before this one waited for a join", got, noJoin)
	}
	for sql, constraint := range map[string]string{
		`update plan_tasks set step_wait = 'join' where task = 'a'`:                            "plan_tasks_step_wait_since_check",
		`update plan_tasks set step_wait = 'review', step_wait_since = now() where task = 'a'`: "plan_tasks_step_wait_check",
	} {
		if err := exec(sql); !refusedBy(err, "23514", constraint) {
			t.Errorf("%s = %v, want the check %s to refuse it (23514)", sql, err, constraint)
		}
	}
	if err := exec(`update plan_tasks set step_wait = 'join', step_wait_since = '2026-12-04 07:00:00+00', join_attempt = 2, join_unmerged = true
		where task = 'a'`); err != nil {
		t.Fatalf("task a's step waits for its join: %v", err)
	}
	if err := exec(`update plan_tasks set step_wait = 'agent', step_wait_since = '2026-12-04 07:00:01+00' where task = 'b'`); err != nil {
		t.Fatalf("task b's step waits for its agent: %v", err)
	}
	for _, payload := range []struct{ kind, body string }{
		{"task_branch", `{"generation":1,"task":"a","attempt":2}`},
		{"notice", `{"kind":"task-join-failed","role":"architect","reason":"task a waits for the join of its needs"}`},
		{"notice", `{"kind":"task-stopped","role":"architect","reason":"the owner stopped task c"}`},
	} {
		if err := exec(`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, 'LEGION-208', $2::jsonb, 0, now(), '')`, payload.kind, payload.body); err != nil {
			t.Fatalf("queue the %s row %s: %v", payload.kind, payload.body, err)
		}
	}

	wayBack := wayBackOf(t, joinWaitVersion, joinWaitRelease)
	for run := 1; run <= 2; run++ {
		if err := exec(wayBack); err != nil {
			t.Fatalf("run %d of the migration's way back: %v", run, err)
		}
	}
	if got, want := rowsAsText(t, st, joinWaitOutbox), []string{"task_branch a false", "notice task-stopped false"}; !slices.Equal(got, want) {
		t.Fatalf("the task_branch rows and notices after the way back = %v, want %v: the key attempt off the row, the notice of the kind the release before does not decode deleted, every other row kept", got, want)
	}
	for _, column := range []string{"join_unmerged", "join_attempt"} {
		if err := exec(`update plan_tasks set ` + column + ` = default`); err == nil || !strings.Contains(err.Error(), "does not exist") {
			t.Fatalf("a write of plan_tasks.%s after the way back = %v, want the column gone", column, err)
		}
	}
	if got := rowsAsText(t, st, `select count(*)::text from schema_version where version = $1`, joinWaitVersion); len(got) != 1 || got[0] != "0" {
		t.Fatalf("the version row after the way back = %v, want none", got)
	}
	if err := exec(`update plan_tasks set step_wait = 'join', step_wait_since = now() where task = 'c'`); !refusedBy(err, "23514", "plan_tasks_step_wait_check") {
		t.Fatalf("the wait for a join after the way back = %v, want the check plan_tasks_step_wait_check to refuse it, as the release before holds it", err)
	}
	if err := exec(releaseBeforesTask, "e"); err != nil {
		t.Fatalf("the write of task e of the release before 20261204000200 after the way back = %v, want it written", err)
	}
	standsAfter := slices.Concat(
		[]string{"a running at step 2, pass 3, waits for ''", "b held at step 1, pass 3, waits for 'agent'"}, standsBefore[2:],
		[]string{"d running at step 1, pass 0, waits for ''", "e running at step 1, pass 0, waits for ''"})
	if got := rowsAsText(t, st, joinWaitStands); !slices.Equal(got, standsAfter) {
		t.Fatalf("the tasks after the way back stand %v, want %v: where they stood, task a's wait for its join ended and task b's wait for its agent kept", got, standsAfter)
	}

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate again after the way back: %v", err)
	}
	noJoin = append(noJoin, "e attempt 0, unmerged false")
	if got := rowsAsText(t, st, joinWaitJoins); !slices.Equal(got, noJoin) {
		t.Fatalf("the joins after the roll forward = %v, want %v: the columns added again, with no join waited for", got, noJoin)
	}
	if err := exec(`update plan_tasks set step_wait = 'join', step_wait_since = now() where task = 'c'`); err != nil {
		t.Fatalf("the wait for a join after the roll forward: %v, want the check to take it again", err)
	}

	// The way back of 20261204000200 drops step_wait, and a rollback past it runs this way back
	// first, newest first, but a project's session after the first runs each way back again.
	if err := exec(wayBackOf(t, stepWaitVersion, stepWaitRelease)); err != nil {
		t.Fatalf("run the way back of the step wait: %v", err)
	}
	if err := exec(wayBack); err != nil {
		t.Fatalf("the way back with step_wait gone: %v, want each statement to run with no error", err)
	}
	// The way back of 20261117034837 drops plan_tasks.
	if err := exec(`drop table plan_tasks cascade`); err != nil {
		t.Fatalf("drop plan_tasks as the way back of 20261117034837 does: %v", err)
	}
	if err := exec(wayBack); err != nil {
		t.Fatalf("the way back once plan_tasks is gone: %v, want each statement to run with no error", err)
	}
}
