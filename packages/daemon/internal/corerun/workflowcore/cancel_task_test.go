package workflowcore_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// cancelHead is the head of the pull request of the task the tests cancel.
const cancelHead = "0123456789abcdef0123456789abcdef01234567"

// cancelWhy is the defect's text the core cancels the task with.
const cancelWhy = "task default of LEGION-208 failed at its head 0123456789abcdef0123456789abcdef01234567, and every task it reads is on main."

// cancelEffect is the core's cancel_task of task default at its tester's place, 3.
var cancelEffect = workflow.Effect{Kind: workflow.EffectCancelTask, Defect: workflow.Defect{Task: "default", Place: 3, Why: cancelWhy}}

// cancelledByCore is the core's state after its step cancels task default (design row 1 of
// INFRA-3570): the task cancelled with no wait, and its passed head, joined head and joined inputs
// cleared.
func cancelledByCore(s *workflow.State) {
	for i := range s.Tasks {
		if s.Tasks[i].ID == "default" {
			s.Tasks[i].State, s.Tasks[i].Wait = workflow.TaskCancelled, ""
			s.Tasks[i].PassedHead, s.Tasks[i].JoinedHead, s.Tasks[i].JoinedInputs = "", "", nil
		}
	}
}

// cancelRig is the issue standing in testing, its task default's pull request open at cancelHead.
func cancelRig(t *testing.T) *rig {
	t.Helper()
	r := newRig(t, phase.Testing, nil)
	r.seedPullRequest(record.PullRequest{State: record.PullRequestOpen, HeadSHA: cancelHead})
	return r
}

// The core's cancel_task queues, in the apply's transaction, the task_cancel row that keeps the
// cancelled task's head under its archival tag before the cancellation commits (R16, design row 1
// of INFRA-3570): the issue's generation, the task, a random work id, the repository and head of
// the task's own pull request, and the defect's text. A second carry at the same head queues no
// second row and mints no second work id. The control applies the same step with no cancel_task,
// and no row is queued.
func TestCarryingCancelTaskQueuesTheRowThatKeepsTheHeadUnderTheArchivalTag(t *testing.T) {
	t.Parallel()
	rows := func(r *rig) []record.TaskCancel { return payloads[record.TaskCancel](r, record.OutboxKindTaskCancel) }
	t.Run("the carrier queues the row", func(t *testing.T) {
		t.Parallel()
		r := cancelRig(t)
		r.carry("cancel", cancelledByCore, cancelEffect)
		got := rows(r)
		if len(got) != 1 {
			t.Fatalf("the task_cancel rows = %+v, want one", got)
		}
		row := got[0]
		if row.Generation != 7 || row.Task != "default" || row.Repository != "sjawhar/legion" || row.Head != cancelHead ||
			row.Reason != cancelWhy || !record.ValidWorkID(row.WorkID) {
			t.Fatalf("the task_cancel row = %+v, want generation 7, task default, sjawhar/legion at %s, the defect's text and a random work id", row, cancelHead)
		}
		r.carry("cancel-again", cancelledByCore, cancelEffect)
		if again := rows(r); len(again) != 1 || again[0] != row {
			t.Fatalf("the task_cancel rows after a second carry at the same head = %+v, want the one row %+v", again, row)
		}
	})
	t.Run("a carry after the commit reuses the disposition's work id", func(t *testing.T) {
		t.Parallel()
		r := cancelRig(t)
		r.carry("cancel", cancelledByCore, cancelEffect)
		queued := rows(r)
		if len(queued) != 1 {
			t.Fatalf("the task_cancel rows after the first carry = %+v, want one", queued)
		}
		first := queued[0]
		r.write(func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `delete from outbox where kind = $1`, string(record.OutboxKindTaskCancel)); err != nil {
				return err
			}
			_, err := record.NewStore().CancelTask(ctx, tx, record.TaskDisposition{Issue: issueKey, Generation: 7, Task: "default",
				WorkID: first.WorkID, Repository: first.Repository, Head: first.Head, Tag: record.ArchivalTag(first.WorkID, first.Head),
				Reason: first.Reason, CancelledAt: epoch})
			return err
		})
		r.carry("cancel-after-commit", cancelledByCore, cancelEffect)
		if got := rows(r); len(got) != 1 || got[0].WorkID != first.WorkID {
			t.Fatalf("the task_cancel rows after the commit = %+v, want one with the disposition's work id %s", got, first.WorkID)
		}
	})
	t.Run("control: the same step with no cancel_task queues no row", func(t *testing.T) {
		t.Parallel()
		r := cancelRig(t)
		r.carry("no-cancel", cancelledByCore)
		if got := rows(r); len(got) != 0 {
			t.Fatalf("the task_cancel rows with no cancel_task = %+v, want none", got)
		}
	})
}

// A task the core moved to cancelled keeps its record row as it stood until the task_cancel row
// commits the cancellation (R16: no cancellation without its tag): Save writes neither the state
// cancelled nor the clear of its heads, its join or its wait. The control is the record's read of
// the task once the cancellation commits, which is cancelled: the core reads it as the core's own
// cancelled state.
func TestATaskTheCoreCancelledKeepsItsRecordUntilTheCancellationCommits(t *testing.T) {
	t.Parallel()
	const joined = "1111111111111111111111111111111111111111"
	r := cancelRig(t)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update plan_tasks set passed_head = $2, joined_head = $2, joined_inputs = '{"a": "2222222222222222222222222222222222222222"}'
			where issue = $1 and generation = 7 and task = 'default'`, issueKey, joined)
		return err
	})
	read := func() record.PlanTask {
		var task record.PlanTask
		r.write(func(ctx context.Context, tx pgx.Tx) error {
			stored, err := record.NewStore().Plan(ctx, tx, issueKey, 7)
			if err != nil {
				return err
			}
			task, _ = stored.TaskOf("default")
			return nil
		})
		return task
	}
	before := read()
	r.carry("cancel", cancelledByCore, cancelEffect)
	after := read()
	if after.State != before.State || after.Place != before.Place || after.PassedHead != joined || after.JoinedHead != joined ||
		len(after.JoinedInputs) != 1 || after.StepWait != before.StepWait {
		t.Fatalf("the task's record after the core cancelled it = %+v, want it as it stood, %+v", after, before)
	}
	if loaded := coreTaskOf(t, r.load(workflow.NewRestart(0)), "default"); loaded.State == workflow.TaskCancelled {
		t.Fatalf("the core reloads task default as %s before the commit, want the state its record holds", loaded.State)
	}
	queued := payloads[record.TaskCancel](r, record.OutboxKindTaskCancel)
	if len(queued) != 1 {
		t.Fatalf("the task_cancel rows the cancel queued = %+v, want one", queued)
	}
	row := queued[0]
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := record.NewStore().CancelTask(ctx, tx, record.TaskDisposition{Issue: issueKey, Generation: 7, Task: "default",
			WorkID: row.WorkID, Repository: row.Repository, Head: row.Head, Tag: record.ArchivalTag(row.WorkID, row.Head),
			Reason: row.Reason, CancelledAt: epoch.Add(time.Minute)})
		return err
	})
	if committed := read(); committed.State != record.TaskCancelled || committed.PassedHead != "" || committed.JoinedHead != "" {
		t.Fatalf("the task's record after the commit = %+v, want it cancelled with its heads cleared", committed)
	}
	if loaded := coreTaskOf(t, r.load(workflow.NewRestart(0)), "default"); loaded.State != workflow.TaskCancelled {
		t.Fatalf("the core reloads the committed task default as %s, want %s", loaded.State, workflow.TaskCancelled)
	}
}

// coreTaskOf is task id of s, failing the test where s holds none.
func coreTaskOf(t *testing.T, s workflow.State, id string) workflow.Task {
	t.Helper()
	for _, task := range s.Tasks {
		if task.ID == id {
			return task
		}
	}
	t.Fatalf("the core's state holds no task %s", id)
	return workflow.Task{}
}
