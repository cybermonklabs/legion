package daemon

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// taskClaimCustody reads whether the task custody holds the claim, and returns the error of a custody it could not
// read. When the claim stands in state out of its work, it wakes the task claim's slot, or the outside tasks of the
// claim's team that the custody does not hold.
func (w *workflowRuntime) taskClaimCustody(c supervise.Claim, state supervise.ClaimState) (bool, error) {
	if c.Issue == "" || w.bootStore == nil || w.life == nil {
		return false, nil
	}
	ctx := pg.Worker(w.life, pg.ClassSupervise)
	exact, err := w.bootStore.HasTaskClaim(ctx, c.Token)
	if err != nil {
		return false, fmt.Errorf("read the task custody of claim %s: %w", c.Token, err)
	}
	endedTaskProcess := state == supervise.StateQueued && !c.ProcessEndedAt().IsZero()
	// An over claim (supervise.ClaimOver) runs no process either: a stop, an own exit or the daemon's end of the
	// session leaves it so on a done issue, and reports it (supervise's endReportsOver).
	over := state == supervise.StateQueued && c.Over
	if supervise.IsGone(state) || state == supervise.StateReady || state == supervise.StateIdle || endedTaskProcess || over {
		if exact {
			go w.wakeTaskClaimSlot(ctx, c)
		} else if w.taskIssues != nil {
			// A slot may still run a retained claim while its team takes an outside task.
			for _, source := range w.taskIssues.outsideOfTeam(c.Issue) {
				go w.wakeTaskObservation(ctx, source)
			}
		}
	}
	return exact, nil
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
		Reason: fmt.Sprintf("Task %s, attempt %s, launch %d.", launch.Task, launch.Attempt, launch.Launch)}
	// A claim a daemon failed before the claims kept their failure sentence (0050_claim_failure) keeps
	// none, and 20261111212544_claim_failure_cause gave a cause only to a failure with a sentence. Such
	// a claim names no cause, so its notice names no failure, as the workflow's noticeFailure does: a
	// notice that names a failure names its cause (record's validateNoticeFailure).
	if fact.Cause != "" {
		notice.Failure = &record.NoticeFailure{
			Cause: string(fact.Cause), Detail: fact.Reason, Death: fact.Death, StartFailure: fact.StartFailure,
			LaunchFailures: record.FailureBudget{Count: fact.Budgets.LaunchFailures, Limit: fact.Limits.LaunchFailures},
			Deaths:         record.FailureBudget{Count: fact.Budgets.Deaths, Limit: fact.Limits.LaunchFailures},
			PromptFailures: record.FailureBudget{Count: fact.Budgets.PromptFailures, Limit: fact.Limits.PromptFailures},
			PromptRetires:  record.FailureBudget{Count: fact.Budgets.PromptRetires, Limit: fact.Limits.PromptRetires},
		}
	}
	return w.noticeTaskLaunchOnce(ctx, c.Issue, "task-launch-failed", launch.BindingID, notice)
}

func (w *workflowRuntime) noticeTaskPlacementRefused(ctx context.Context, role claim.Role, launch store.SavedTaskLaunch, refusal error) error {
	reason := storetext.FarSideError(refusal.Error())
	notice := record.Notice{Kind: "worker-died", Role: role,
		Reason: fmt.Sprintf("Task %s, attempt %s, launch %d.", launch.Task, launch.Attempt, launch.Launch),
		Failure: &record.NoticeFailure{Cause: string(supervise.CauseLaunchRefused),
			Detail: reason, StartFailure: reason},
	}
	key := fmt.Sprintf("%s/%x", launch.BindingID, sha256.Sum256([]byte(refusal.Error())))
	return w.noticeTaskLaunchOnce(ctx, launch.Issue, "task-launch-placement-refused", key, notice)
}

// unprovedEndNoticeAfter is how long the end of a start stays unproved before the architect hears of it.
const unprovedEndNoticeAfter = 10 * time.Minute

// noticeUnprovedTaskEnd tells the architect that nothing shows what became of a start, and that its place
// waits for that. A restart of the daemon starts the time again.
func (w *workflowRuntime) noticeUnprovedTaskEnd(ctx context.Context, launch store.SavedTaskLaunch, cause error) error {
	now := w.clockNow()
	first, _ := w.unprovedEnds.LoadOrStore(launch.TaskLaunch, now)
	since := first.(time.Time)
	if now.Sub(since) < unprovedEndNoticeAfter {
		return nil
	}
	c, found, err := w.bootStore.ReadClaim(ctx, launch.Claim)
	if err != nil || !found {
		return errors.Join(err, fmt.Errorf("the architect cannot be told of launch %d of %s task %s: its claim %s is not read", launch.Launch, launch.Issue, launch.Task, launch.Claim))
	}
	return w.noticeTaskLaunchOnce(ctx, c.Issue, "task-end-unproved", launch.BindingID, record.Notice{Kind: "worker-died", Role: c.Role,
		Reason: fmt.Sprintf("Task %s of %s, attempt %s, launch %d: Legion has asked since %s what became of this start, and nothing proves that it left no process. "+
			"Nothing takes its place before that proof, and Legion goes on asking.%s The last try: %s",
			launch.Task, launch.Issue, launch.Attempt, launch.Launch, since.UTC().Format(time.RFC3339), heldEndWayOut("that place", launch.ProcessLocator),
			storetext.FarSideError(cause.Error()))})
}

// heldEndWayOut is the way out for a person when the pod or the actor that loc names does not prove
// the end of what ran in it, and what is held ("the task", "that place") still waits for that end. A
// pane, or no locator, has none. An actor's names the issue of the claim, the issue whose actor the
// claim runs in: an outside task's claim is one of its team's issue, and it runs in that issue's
// actor, not in the actor of the task's own issue.
func heldEndWayOut(held string, loc *runtime.Locator) string {
	switch {
	case loc == nil:
	case loc.Sandbox != nil:
		return fmt.Sprintf(" If %s still waits, and the pod %s/%s still has the UID %s, delete that pod to go on. "+
			"A pod with another UID is a later one: leave it. The delete ends every agent in the pod. "+
			"Do not force it while the node of the pod runs, because then the work can go on unseen.",
			held, loc.Sandbox.Namespace, loc.Sandbox.Name, loc.Sandbox.PodUID)
	case loc.Actor != nil:
		if issue, ok := loc.Claim.Issue(); ok {
			return fmt.Sprintf(" If %s still waits, and the work of %s is saved elsewhere, `legion actor delete --issue %s --rescued` deletes its actor %s/%s (UID %s) and the actor's volume to go on. "+
				"The delete ends every agent in the actor. The daemon refuses it (409 ACTOR_HELD), and names why, while a role runs in the actor or a launcher of the actor is not connected.",
				held, issue, issue, loc.Actor.Atespace, loc.Actor.Name, loc.Actor.UID)
		}
	}
	return ""
}

func (w *workflowRuntime) noticeTaskLaunchOnce(ctx context.Context, issue, source, key string, notice record.Notice) error {
	row, err := record.NewOutboxRow(issue, notice, w.clockNow())
	if err != nil {
		return err
	}
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `insert into processed_events (source, event_id) values ($1, $2) on conflict do nothing`, source, key)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return w.records.Enqueue(ctx, tx, row)
	}); err != nil {
		return err
	}
	w.wakeOutbox(issue, row.Kind)
	return nil
}
