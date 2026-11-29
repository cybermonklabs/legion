package store

import (
	"context"
	"strings"
	"testing"
)

// taskHeldVersion is the version of the migration this file tests, so the test can migrate through
// everything before it whatever lands beside it.
const taskHeldVersion = 20261129171703

// taskHeldRelease names the release whose way back the migration's header carries, as a failure to
// read that block names it.
const taskHeldRelease = "the release that holds a task where it stands"

// 20261129171703 lets a task be held where it stands, for the reason of its hold. The database is
// one the release before wrote, migrated through every version below this one (the newest of them
// 20261129005419_design_news_agents), with its issues and plans written in that release's columns
// by plain SQL: hold_reason is unknown before the migration, which is what shows the fixture is
// the old shape. The running task of an issue held at the upgrade reads held with the issue's hold
// reason, so the hold is one fact of the task: a hold for a failed claim (no reason, NULL on the
// issue), an escalated hold and a hold for the issue's children alike, each at its place and with
// its counts. A task of another generation, the task of an issue that is not held, and the stopped
// task of an issue held because its task was stopped keep their state. The store refuses a hold
// reason on a task that is not held, a reason that holds no task, and a state that is none. The way
// back the migration's header gives writes each held task running again with no reason and drops
// the column, and Migrate then holds the task of each held issue again. The way back runs again
// with no error, as each project's session of a rollback runs it: where the column is gone, and
// where plan_tasks is, which the way back of 20261117034837 drops.
//
// The fault it catches is an upgrade that leaves the running task of a held issue running (its
// control: the migration without its update, where the task of each held issue reads running).
func TestMigrationTaskHeldHoldsTheTaskOfEachHeldIssue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, taskHeldVersion-1)
	exec := func(sql string, args ...any) error {
		_, err := st.Pool().Exec(ctx, sql, args...)
		return err
	}
	issue := func(key, phase string, generation int, heldFrom, reason any) {
		t.Helper()
		if err := exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, held_from, hold_reason)
			values ($1, $1, 'LEGION', 'root', $2, $3, 'in_progress', 'A', 1, $4, $5)`, key, phase, generation, heldFrom, reason); err != nil {
			t.Fatalf("record %s before the migration: %v", key, err)
		}
	}
	task := func(key string, generation int, state, kind string, position int) {
		t.Helper()
		if err := exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ($1, $2, 1, 'owner', 'artifact', 'legion-legion-legion-208-architect', now())`, key, generation); err != nil {
			t.Fatalf("record the plan of %s at generation %d before the migration: %v", key, generation, err)
		}
		if err := exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position, pass)
			values ($1, $2, 'a', 1, 'Build the widget.', $3, $4, $5, 3)`, key, generation, state, kind, position); err != nil {
			t.Fatalf("record task a of %s at generation %d before the migration: %v", key, generation, err)
		}
	}
	issue("LEGION-208", "held", 1, "implementing", "escalated")
	task("LEGION-208", 1, "running", "step", 2)
	issue("LEGION-209", "held", 2, "reviewing", nil)
	task("LEGION-209", 2, "running", "step", 2)
	task("LEGION-209", 1, "running", "step", 2)
	issue("LEGION-210", "held", 1, "implementing", "task-stopped")
	task("LEGION-210", 1, "stopped", "step", 2)
	issue("LEGION-211", "implementing", 1, nil, nil)
	task("LEGION-211", 1, "running", "step", 2)
	issue("LEGION-212", "held", 1, "retro", "children")
	task("LEGION-212", 1, "running", "retro", 0)
	if err := exec("update plan_tasks set hold_reason = ''"); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("update plan_tasks set hold_reason before the migration = %v, want the column unknown: the fixture is not the old shape", err)
	}

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the held task: %v", err)
	}
	type stands struct {
		state, reason, kind string
		position, pass      int
	}
	read := func(key string, generation int) stands {
		t.Helper()
		var s stands
		if err := st.Pool().QueryRow(ctx, `select state, hold_reason, running_kind, position, pass
			from plan_tasks where issue = $1 and generation = $2 and task = 'a'`, key, generation).Scan(
			&s.state, &s.reason, &s.kind, &s.position, &s.pass); err != nil {
			t.Fatalf("read task a of %s at generation %d: %v", key, generation, err)
		}
		return s
	}
	wants := []struct {
		key        string
		generation int
		want       stands
	}{
		{"LEGION-208", 1, stands{state: "held", reason: "escalated", kind: "step", position: 2, pass: 3}},
		{"LEGION-209", 2, stands{state: "held", reason: "", kind: "step", position: 2, pass: 3}},
		{"LEGION-209", 1, stands{state: "running", kind: "step", position: 2, pass: 3}},
		{"LEGION-210", 1, stands{state: "stopped", kind: "step", position: 2, pass: 3}},
		{"LEGION-211", 1, stands{state: "running", kind: "step", position: 2, pass: 3}},
		{"LEGION-212", 1, stands{state: "held", reason: "children", kind: "retro", position: 0, pass: 3}},
	}
	for _, w := range wants {
		if got := read(w.key, w.generation); got != w.want {
			t.Errorf("task a of %s at generation %d after the migration = %+v, want %+v", w.key, w.generation, got, w.want)
		}
	}
	for sql, constraint := range map[string]string{
		`update plan_tasks set hold_reason = 'escalated' where issue = 'LEGION-211'`:    "plan_tasks_hold_reason_held_check",
		`update plan_tasks set hold_reason = 'task-stopped' where issue = 'LEGION-208'`: "plan_tasks_hold_reason_check",
		`update plan_tasks set state = 'paused' where issue = 'LEGION-211'`:             "plan_tasks_state_check",
	} {
		if err := exec(sql); !refusedBy(err, "23514", constraint) {
			t.Errorf("%s = %v, want the check %s to refuse it (23514)", sql, err, constraint)
		}
	}

	wayBack := wayBackOf(t, taskHeldVersion, taskHeldRelease)
	for run := 1; run <= 2; run++ {
		if err := exec(wayBack); err != nil {
			t.Fatalf("run %d of the migration's way back: %v", run, err)
		}
	}
	for _, w := range wants {
		var state string
		if err := st.Pool().QueryRow(ctx, `select state from plan_tasks where issue = $1 and generation = $2 and task = 'a'`,
			w.key, w.generation).Scan(&state); err != nil {
			t.Fatalf("read task a of %s at generation %d after the way back: %v", w.key, w.generation, err)
		}
		want := w.want.state
		if want == "held" {
			want = "running"
		}
		if state != want {
			t.Errorf("task a of %s at generation %d after the way back = %q, want %q, a state the release before reads", w.key, w.generation, state, want)
		}
	}
	if err := exec(`update plan_tasks set state = 'held' where issue = 'LEGION-211'`); !refusedBy(err, "23514", "plan_tasks_state_check") {
		t.Fatalf("a write of a held task after the way back = %v, want the state check of the release before to refuse it (23514)", err)
	}
	if err := exec(`update plan_tasks set hold_reason = ''`); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("a write of hold_reason after the way back = %v, want the column gone", err)
	}
	if got := rowsAsText(t, st, `select count(*)::text from schema_version where version = 20261129171703`); len(got) != 1 || got[0] != "0" {
		t.Fatalf("the version row after the way back = %v, want none", got)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate again after the way back: %v", err)
	}
	for _, w := range wants {
		if got := read(w.key, w.generation); got != w.want {
			t.Errorf("task a of %s at generation %d after the roll forward = %+v, want %+v", w.key, w.generation, got, w.want)
		}
	}

	// The way back of 20261117034837 drops plan_tasks, and a project's session after the first
	// runs this way back again once the table is gone.
	if err := exec(wayBack); err != nil {
		t.Fatalf("run the way back to drop the column again: %v", err)
	}
	if err := exec(`drop table plan_tasks cascade`); err != nil {
		t.Fatalf("drop plan_tasks as the way back of 20261117034837 does: %v", err)
	}
	if err := exec(wayBack); err != nil {
		t.Fatalf("the way back once plan_tasks is gone: %v, want each statement to run with no error", err)
	}
}
