package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// The owner's retro after a close: the retro after the close of a run whose retro the owner does
// (Walk.OwnerAt of the retro, retroClosePlan.owner). It is told only as an owner-step, never as a
// worker's start task: the owner's claim is the issue's own architect, told its steps by notices
// (tellOwner), with the retro's task id, its place and its run's count of starts, as every owner's
// step is, so the owner reports it with complete_step from those fields (ownersRetroReport). The
// close reads whether its owner-step reached a session (ownersRetroUntold) and opens it
// (openOwnersRetroAfterClose).

// ownersRetroReport is how the task of the owner's retro after a close says the retro is reported
// (retroAfterCloseTask).
const ownersRetroReport = " Report the retro with the legion tool's complete_step, step 0, with the task and the run its owner-step names, plan_rating and plan_reason, and no verdict."

// ownersRetroUntold says whether the owner-step of the retro the owner of issue does, step on the
// walk of its run (recorded false where the walk records no steps), reached no session of the
// owner yet: the told mark of its run is empty (record.Store.OwnerStepTold), which the outbox
// writes as the listener takes the notice. A queued owner-step and one that finished undelivered
// reached nobody, and the close tells the retro again as the retro after the close
// (openOwnersRetroAfterClose); one that reached a session is that session's turn, which goes on.
func (e *Engine) ownersRetroUntold(ctx context.Context, tx pgx.Tx, issue record.Issue, step standing, recorded bool) (bool, error) {
	if !recorded {
		return true, nil
	}
	told, err := e.store.OwnerStepTold(ctx, tx, issue.Key, step.place)
	return told == (record.OwnerTold{}), err
}

// openOwnersRetroAfterClose opens the retro plan names on issue's run where the owner does it
// (openRetroAfterClose for plan.owner), stood being issue as it stood in that run's retro and w
// that run's walk, read where plan hands the retro its task. The run's record opens the retro as
// every retro after a close opens (openRetroRun). A retro owed tells the owner its task from the
// start of its step row (startStep, the one place a run of the owner's is told), and a retro whose
// owner-step reached no session yet drops the run's queued owner-step and tells the retro after the
// close in its place (tellOwnersRetroAgain), so the owner hears it once, with the task of the
// closed issue (ownersRetroAfterCloseTask). A running retro is told nothing: its turn goes on.
func (e *Engine) openOwnersRetroAfterClose(ctx context.Context, tx pgx.Tx, issue, stood record.Issue, plan retroClosePlan, w Walk, pr *record.PullRequest) error {
	var task string
	if plan.handsTask() {
		var err error
		if task, err = e.ownersRetroAfterCloseTask(ctx, tx, issue, stood, w, pr); err != nil {
			return err
		}
	}
	if err := e.openRetroRun(ctx, tx, issue, stood, plan, w, task); err != nil || plan.kind != retroCloseQueued {
		return err
	}
	return e.tellOwnersRetroAgain(ctx, tx, issue, stood, w, plan.starts, task)
}

// ownersRetroAfterCloseTask is the task of the owner's retro after the close of issue, stood being
// issue as it stood in the retro of the run that owes it and w that run's walk, with pr, the issue's
// pull request row (nil for none): the task of every retro after a close (retroAfterCloseTaskOn),
// reported with complete_step (ownersRetroReport).
func (e *Engine) ownersRetroAfterCloseTask(ctx context.Context, tx pgx.Tx, issue, stood record.Issue, w Walk, pr *record.PullRequest) (string, error) {
	return e.retroAfterCloseTaskOn(ctx, tx, issue, stood, w, pr, ownersRetroReport)
}

// tellOwnersRetroAgain tells the owner of issue, closed with the retro of stood's run open, that
// retro as the retro after the close: the run's queued owner-step, which named the retro of an
// issue still in the workflow, is dropped (record.Store.DropOwnerSteps), and one owner-step of the
// same run, its count of starts starts, is queued with task, the retro's task after the close
// (ownersRetroAfterCloseTask), through the one writer of the notice (tellOwner), in the close's
// transaction.
func (e *Engine) tellOwnersRetroAgain(ctx context.Context, tx pgx.Tx, issue, stood record.Issue, w Walk, starts int64, task string) error {
	step, ok := retroStep(w, stood)
	if !ok {
		return fmt.Errorf("tell the retro after the close of %s run %d: the walk of its run holds no retro", issue.Key, stood.Generation)
	}
	step.owner = true
	if err := e.store.DropOwnerSteps(ctx, tx, issue.Key, stepRun(step.place, starts)); err != nil {
		return err
	}
	return e.tellOwner(ctx, tx, stood, step, starts, task)
}
