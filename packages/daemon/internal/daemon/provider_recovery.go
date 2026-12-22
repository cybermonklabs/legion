package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

const missingRootsKept = 4096

func (w *workflowRuntime) recoveryRootMissing(issue, root string) {
	w.recoveryRootOnce.Do(func() { w.missingRoots = intake.NewRecentKeys[string](missingRootsKept) })
	if w.missingRoots.Add(issue) {
		w.log.Warn("recovery: the tree's root has no record among its members, so the root holds no recovery", "issue", issue, "root", root)
	}
}

// providerErrorTurnEnded receives a committed turn from the supervisor. The
// machine may still hold its claim lock, so it never waits for a workflow write.
func (w *workflowRuntime) providerErrorTurnEnded(c supervise.Claim, reason string) {
	if c.Issue == "" || w.admission == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(pg.Worker(context.Background(), pg.ClassFacts), readyReleaseTimeout)
		defer cancel()
		if err := store.TransactScoped(ctx, w.pool, "decide recovery after a provider error", treelock.ForIssueIfRecorded(c.Issue),
			func(ctx context.Context, tx pgx.Tx) error {
				return w.decideProviderRecovery(ctx, tx, c, reason)
			}); err != nil {
			w.log.Warn("decide claim recovery after a provider error", "claim", c.Token, "error", err)
		}
	}()
}

func (w *workflowRuntime) decideProviderRecovery(ctx context.Context, tx pgx.Tx, c supervise.Claim, reason string) error {
	issue, err := w.records.Issue(ctx, tx, c.Issue)
	if err != nil || issue == nil {
		return err
	}
	// Read the stored claim, not a machine lock under the write barrier. A
	// newer error can extend this run without making the sixth report stale.
	if w.bootStore != nil {
		current, found, err := w.bootStore.ClaimOfProjectTx(ctx, tx, c.Project, c.Token)
		if err != nil || !found {
			return err
		}
		reportedAt := c.ProviderErrorAt.Truncate(time.Microsecond)
		if current.Generation != c.Generation || current.ProviderErrorRun < c.ProviderErrorRun ||
			current.ProviderErrorAt.Before(reportedAt) ||
			(current.ProviderErrorRun == c.ProviderErrorRun && current.ProviderErrorAt.After(reportedAt)) ||
			current.CleanTurnAt.After(c.CleanTurnAt.Truncate(time.Microsecond)) {
			return nil
		}
	}
	c.Tree = issue.Tree
	members, err := w.records.TreeIssues(ctx, tx, issue.Tree)
	if err != nil {
		return err
	}
	hold := record.RecoveryHeld(*issue, members, record.RecoveryStops{})
	if hold.MissingRoot != "" {
		w.recoveryRootMissing(issue.Key, hold.MissingRoot)
	}
	at := w.engine.Now().UTC()
	if hold.Held() {
		if c.ProviderErrorRun == record.ProviderErrorThreshold {
			return w.providerRecoveryNotice(ctx, tx, *issue, c, reason, at)
		}
		return nil
	}
	mark, found, err := w.records.RecoveryMark(ctx, tx, c.Token, record.RecoveryProviderErrors)
	if err != nil {
		return err
	}
	// A legacy notice queued while work was stopped did not run a step.
	due, step := record.ProviderErrorDue(mark, found && mark.Step > 0, c.ProviderErrorRun, c.ProviderErrorAt, c.CleanTurnAt)
	switch due {
	case record.DueNothing:
		return nil
	case record.DueStep:
		return record.EnqueueRecovery(ctx, tx, w.records, *issue, c.Token, c.Role, record.RecoveryProviderErrors, step, 0, at)
	case record.DueAsToday:
		if c.ProviderErrorRun != record.ProviderErrorThreshold {
			return nil
		}
		if mark.Outcome == record.RecoverySpent {
			return w.providerRecoveryNotice(ctx, tx, *issue, c, reason, at)
		}
	}
	return w.spendProviderRecovery(ctx, tx, *issue, c, providerRecoveryReason(reason, mark), at)
}

// spendProviderRecovery is a single write decision: no controller means no
// spend, no architect notice and no controller notice. Only the spend winner
// writes notices, and only a queued controller notice records an outage tell.
func (w *workflowRuntime) spendProviderRecovery(ctx context.Context, tx pgx.Tx, issue record.Issue, c supervise.Claim, reason string, at time.Time) error {
	session, err := w.records.ControllerSession(ctx, tx, issue.Project)
	if err != nil || session == "" {
		return err
	}
	won, err := w.records.SpendRecovery(ctx, tx, c.Token, record.RecoveryProviderErrors, at)
	if err != nil || !won {
		return err
	}
	return w.providerRecoveryNotice(ctx, tx, issue, c, reason, at)
}

func (w *workflowRuntime) providerRecoveryNotice(ctx context.Context, tx pgx.Tx, issue record.Issue, c supervise.Claim, reason string, at time.Time) error {
	notice := record.Notice{Kind: record.ProviderErrorsNotice, Role: c.Role, Reason: reason}
	if !claim.IsTreeArchitect(c.Role, issue.Key, issue.Tree) {
		row, err := record.NewOutboxRow(issue.Key, notice, at)
		if err != nil {
			return err
		}
		if err := w.records.Enqueue(ctx, tx, row); err != nil {
			return err
		}
	}
	told, err := w.records.ProviderOutageTold(ctx, tx, c.Project, c.Token)
	if err != nil || told {
		return err
	}
	controller := record.ControllerNotice(notice)
	controller.Claim = intake.NamedClaim(c)
	queued, err := w.admission.TellController(ctx, tx, controller, issue.Key)
	if err != nil || !queued {
		return err
	}
	return w.records.MarkProviderOutageTold(ctx, tx, c.Token, at)
}

func providerRecoveryReason(reason string, mark record.RecoveryMark) string {
	steps := "a fresh session"
	if mark.Step > 1 {
		steps = "compaction and a fresh session"
	}
	if mark.Refusal != "" {
		return fmt.Sprintf("%s. The daemon tried %s; its fresh session was refused: %s", reason, steps, mark.Refusal)
	}
	return fmt.Sprintf("%s. The daemon already tried %s", reason, steps)
}
