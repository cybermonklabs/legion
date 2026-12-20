package store

import (
	"context"
	"slices"
	"testing"
)

// verifyingWaitVersion is the migration that lets plan_tasks.step_wait hold 'verifying'.
const verifyingWaitVersion = 20261220011613

// 20261220011613 lets a held task wait for a verifying: a passed task, and a running task that
// waited for its attestation, held for its claim or not. Its way back gives each wait back as the
// earlier release's settle left it, before that release starts: the running task, and the task held
// while it ran, wait for their attestation again, from the moment the verifying wait began, and the
// passed task for nothing; a task that waited for its attestation all along keeps its wait and its
// moment. The check is then the earlier one again, which refuses a verifying wait (SQLSTATE 23514).
// The way back can run twice, and the roll forward admits the wait again. The control: before the
// way back the check admits the verifying wait of each task.
func TestTheVerifyingWaitsWayBackGivesEachHeldTaskItsEarlierWait(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, verifyingWaitVersion)
	exec := func(sql string, args ...any) error {
		_, err := st.Pool().Exec(ctx, sql, args...)
		return err
	}
	must := func(sql string, args ...any) {
		t.Helper()
		if err := exec(sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	must(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ('LEGION-208', 1, 1, 'owner', 'plan', 'owner', now())`)
	must(`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position)
		values ('LEGION-208', 1, 'a', 1, 'A', 'passed', 'step', 2), ('LEGION-208', 1, 'c', 1, 'C', 'running', 'step', 1),
		('LEGION-208', 1, 'd', 1, 'D', 'running', 'step', 1), ('LEGION-208', 1, 'h', 1, 'H', 'held', 'step', 1)`)
	must(`update plan_tasks set step_wait = 'verifying', step_wait_since = '2026-12-20 01:00:00+00' where task in ('a', 'c', 'h')`)
	must(`update plan_tasks set step_wait = 'attestation', step_wait_since = '2026-12-20 00:30:00+00' where task = 'd'`)
	waits := `select task || ' ' || state || ' ' || quote_literal(step_wait) || ' ' ||
		coalesce(to_char(step_wait_since at time zone 'UTC', 'HH24:MI'), '-') from plan_tasks order by task`
	if got, want := rowsAsText(t, st, waits), []string{"a passed 'verifying' 01:00", "c running 'verifying' 01:00",
		"d running 'attestation' 00:30", "h held 'verifying' 01:00"}; !slices.Equal(got, want) {
		t.Fatalf("the waits before the way back = %v, want %v: the check admits a verifying wait of a passed and a running task", got, want)
	}
	back := wayBackOf(t, verifyingWaitVersion, "the verifying wait")
	must(back)
	must(back)
	if got, want := rowsAsText(t, st, waits), []string{"a passed '' -", "c running 'attestation' 01:00",
		"d running 'attestation' 00:30", "h held 'attestation' 01:00"}; !slices.Equal(got, want) {
		t.Fatalf("the waits after the way back = %v, want %v", got, want)
	}
	if err := exec(`update plan_tasks set step_wait = 'verifying' where task = 'c'`); !refusedBy(err, "23514", "plan_tasks_step_wait_check") {
		t.Fatalf("a verifying wait after the way back: %v; want the check to refuse it (23514)", err)
	}
	if timesRecorded(t, st, verifyingWaitVersion) != 0 {
		t.Fatal("the way back kept the migration's version")
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("roll forward: %v", err)
	}
	if err := exec(`update plan_tasks set step_wait = 'verifying' where task = 'c'`); err != nil {
		t.Fatalf("a verifying wait after the roll forward: %v; want it admitted", err)
	}
}
