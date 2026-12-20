package record_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	. "github.com/sjawhar/legion/daemon/internal/record"
)

// INFRA-3570 rollback check, run at main 7e7470c1 (the release before the verifying wait): a store
// that holds a verifying wait, as the release after writes it on a database whose way back did not
// run, is read by this release's Plan with no error, and the wait reads as the word stored. The
// check is widened by hand first, as migration 20261220011613 widens it; the control is the same
// write refused by this release's own check before that.
func TestTheReleaseBeforeReadsAVerifyingWaitAsItsWord(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	inTx(t, st, func(tx pgx.Tx) {
		heldPlanTasks(t, tx)
		must(t, NewStore().MoveTask(ctx, tx, taskOf(t, tx, planIssue, 1, "a").ID, TaskPlace{Kind: PlaceStep, Position: 2}, TaskPassed))
	})
	err := func() error {
		_, err := st.Pool().Exec(ctx, `update plan_tasks set step_wait = 'verifying', step_wait_since = now() where task = 'c'`)
		return err
	}()
	if err == nil {
		t.Fatal("control: this release's check admitted a verifying wait; want it refused")
	}
	for _, sql := range []string{
		`alter table plan_tasks drop constraint plan_tasks_step_wait_check`,
		`alter table plan_tasks add constraint plan_tasks_step_wait_check check (step_wait in ('', 'join', 'agent', 'attestation', 'verifying'))`,
		`update plan_tasks set step_wait = 'verifying', step_wait_since = now() where task in ('a', 'c')`,
	} {
		if _, err := st.Pool().Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	inTx(t, st, func(tx pgx.Tx) {
		for _, id := range []string{"a", "c"} {
			task := taskOf(t, tx, planIssue, 1, id)
			t.Logf("the release before reads task %s: state %s, wait %q since %v", id, task.State, task.StepWait, task.StepWaitSince)
			if task.StepWait != StepWait("verifying") {
				t.Errorf("task %s reads its wait as %q, want the word stored", id, task.StepWait)
			}
		}
	})
}
