package daemon

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (w *workflowRuntime) taskClaimObservation(c supervise.Claim, state supervise.ClaimState) bool {
	if c.Issue == "" || w.bootStore == nil || w.life == nil {
		return false
	}
	ctx := pg.Worker(w.life, pg.ClassSupervise)
	exact, err := w.bootStore.HasTaskClaim(ctx, c.Token)
	if err != nil {
		w.log.Warn("read task custody for the claim's observation", "claim", c.Token, "error", err)
		return true
	}
	endedTaskProcess := state == supervise.StateQueued && !c.ProcessEndedAt().IsZero()
	if state == supervise.StateFailed || state == supervise.StateReady || state == supervise.StateIdle || endedTaskProcess {
		if exact {
			go w.wakeTaskClaimSlot(ctx, c)
		} else if w.taskIssues != nil {
			// A slot may still run a retained claim while its team takes an outside task.
			for _, source := range w.taskIssues.outsideOfTeam(c.Issue) {
				go w.wakeTaskObservation(ctx, source)
			}
		}
	}
	return exact
}

func (w *workflowRuntime) wakeTaskClaimSlot(ctx context.Context, c supervise.Claim) {
	w.wakeTaskClaimStart(ctx, c, func() {})
}

func (w *workflowRuntime) wakeTaskClaimStart(ctx context.Context, c supervise.Claim, passed func()) {
	launches, err := w.bootStore.TaskClaimLaunches(ctx, c.Token)
	if err != nil {
		w.log.Warn("read original task launches for an observation", "claim", c.Token, "error", err)
	}
	seen := map[string]bool{c.Issue: true}
	w.wakeTaskIssueThen(ctx, c.Issue, passed)
	for _, launch := range launches {
		if !seen[launch.Issue] {
			seen[launch.Issue] = true
			w.wakeTaskObservation(ctx, launch.Issue)
		}
	}
}

func (w *workflowRuntime) wakeTaskObservation(ctx context.Context, issue string) {
	w.wakeTaskIssueThen(ctx, issue, func() {})
}

func (w *workflowRuntime) wakeTaskIssueThen(ctx context.Context, issue string, passed func()) {
	if w.taskIssues == nil || ctx.Err() != nil {
		return
	}
	if err := w.wakeTaskIssue(ctx, issue, passed); err != nil && ctx.Err() == nil {
		w.log.Warn("reconcile a task launch observation", "issue", issue, "error", err)
	}
}

func (w *workflowRuntime) noticeTaskLaunchFailure(ctx context.Context, c supervise.Claim, launch store.SavedTaskLaunch) error {
	fact := intake.ClaimFailedOf(c, w.limits)
	notice := record.Notice{Kind: "worker-died", Role: c.Role,
		Reason: fmt.Sprintf("Task %s, attempt %s, launch %d.", launch.Task, launch.Attempt, launch.Launch),
		Failure: &record.NoticeFailure{
			Cause: string(fact.Cause), Detail: fact.Reason, Death: fact.Death, StartFailure: fact.StartFailure,
			LaunchFailures: record.FailureBudget{Count: fact.Budgets.LaunchFailures, Limit: fact.Limits.LaunchFailures},
			Deaths:         record.FailureBudget{Count: fact.Budgets.Deaths, Limit: fact.Limits.LaunchFailures},
			PromptFailures: record.FailureBudget{Count: fact.Budgets.PromptFailures, Limit: fact.Limits.PromptFailures},
			PromptRetires:  record.FailureBudget{Count: fact.Budgets.PromptRetires, Limit: fact.Limits.PromptRetires},
		},
	}
	row, err := record.NewOutboxRow(c.Issue, notice, w.clockNow())
	if err != nil {
		return err
	}
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `insert into processed_events (source, event_id) values ('task-launch-failed', $1) on conflict do nothing`, launch.BindingID)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return w.records.Enqueue(ctx, tx, row)
	}); err != nil {
		return err
	}
	w.wakeOutbox(c.Issue, row.Kind)
	return nil
}
