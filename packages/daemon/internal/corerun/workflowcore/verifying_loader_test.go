package workflowcore_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The loader's contract VerifyingAllFinished: a state loaded while a task verifies has every other
// task done, passed or left. Each case stores the plan a, j and m, m needing a and j on a run that
// attests, a done, m done at its merge and the issue's own state verifying, as an entry into
// verifying writes them; the cases differ only in j. Where j is done or passed, m loads verifying
// (the controls). Where j runs, or waits unstarted, the loader either refuses the load or reads m
// done: a state with m verifying beside a task that is not finished is one the core's verifying
// guards (rerunsDone, rejoinAttester) would read as no task able to run again.
func TestALoadWhileATaskVerifiesHasEveryOtherTaskFinished(t *testing.T) {
	t.Parallel()
	pair := []string{"implementer", "reviewer"}
	for _, tc := range []struct {
		name     string
		j        func(ctx context.Context, tx pgx.Tx) error
		jState   workflow.TaskState
		jAt      int64
		finished bool
	}{
		{name: "j done", j: func(ctx context.Context, tx pgx.Tx) error {
			return standTask(ctx, tx, "j", contractStep(2), record.TaskDone)
		}, jState: workflow.TaskDone, jAt: 2, finished: true},
		{name: "j passed", j: func(ctx context.Context, tx pgx.Tx) error {
			return standTask(ctx, tx, "j", contractStep(2), record.TaskPassed)
		}, jState: workflow.TaskPassed, jAt: 2, finished: true},
		{name: "j running", j: func(ctx context.Context, tx pgx.Tx) error {
			return standTask(ctx, tx, "j", contractStep(1), record.TaskRunning)
		}, jState: workflow.TaskRunning, jAt: 1},
		{name: "j unstarted", j: func(context.Context, pgx.Tx) error { return nil }, jState: workflow.TaskRunning, jAt: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Admitted, nil)
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				if err := putContractPlan(ctx, tx, true, contractTask{id: "a", roles: pair}, contractTask{id: "j", roles: pair},
					contractTask{id: "m", needs: []string{"a", "j"}, roles: pair}); err != nil {
					return err
				}
				if err := standTask(ctx, tx, "a", contractStep(2), record.TaskDone); err != nil {
					return err
				}
				if err := tc.j(ctx, tx); err != nil {
					return err
				}
				if err := standTask(ctx, tx, "m", contractMerge, record.TaskDone); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `update issues set issue_state = $2, phase = $3 where key = $1`,
					issueKey, string(record.IssueVerifying), string(phase.Verifying))
				return err
			})
			if n := r.count(`select count(*) from issues where key = $1 and issue_state = 'verifying'`, issueKey); n != 1 {
				t.Fatalf("issues stored verifying = %d, want 1: this case proves nothing", n)
			}
			if n := r.count(`select count(*) from plan_tasks where issue = $1 and generation = 7 and task = 'm' and state = 'done' and running_kind = 'merge'`,
				issueKey); n != 1 {
				t.Fatalf("m stored done at its merge = %d, want 1: this case proves nothing", n)
			}

			var loaded workflow.State
			var refused error
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				kept, err := keptOf(ctx, tx)
				if err != nil {
					return err
				}
				loaded, refused = r.adapter().Load(ctx, tx, issueKey, workflow.Event{}, kept)
				return nil
			})
			if refused != nil {
				if tc.finished {
					t.Fatalf("the load with j %s answers %v, want the state loaded", tc.jState, refused)
				}
				t.Logf("the load with %s is refused: %v", tc.name, refused)
				return
			}
			m, j := verifyingTask(t, loaded, "m"), verifyingTask(t, loaded, "j")
			if j.State != tc.jState || j.At != tc.jAt {
				t.Fatalf("j loads %s at %d, want %s at %d: this case proves nothing", j.State, j.At, tc.jState, tc.jAt)
			}
			want := workflow.TaskDone
			if tc.finished {
				want = workflow.TaskVerifying
			}
			if m.State != want {
				t.Fatalf("m loads %s beside j %s at %d, want %s: a task verifies only where every other task is done, passed or left",
					m.State, j.State, j.At, want)
			}
		})
	}
}

// verifyingTask is task id of s, failing the test where s holds none.
func verifyingTask(t *testing.T, s workflow.State, id string) workflow.Task {
	t.Helper()
	for _, task := range s.Tasks {
		if task.ID == id {
			return task
		}
	}
	t.Fatalf("the loaded state holds no task %s: %+v", id, s.Tasks)
	return workflow.Task{}
}
