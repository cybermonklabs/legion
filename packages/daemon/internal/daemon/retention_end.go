package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// retentionEnd is the retention_end executor (record.RetentionEnd, decision 17 of
// dispatch://INFRA-4730): at the deadline a linger of the release before left one issue
// (record.Issue.RetainedUntil), for that issue while it stays out of Legion's work, and after any
// production check it owes, it does what that linger's expiry did for it alone — each suspended or
// failed claim of it retires with its session kept (supervise.RequestIssueClose), as that expiry's
// close retired every claim it could stop, the decline of an idle release of it and the record of
// its pods' disks go (forgetIdleRelease), and its workspace on the daemon's own host is removed
// (removeRetainedWorkspace), called here directly, with no workspace_remove row, which waits for
// every claim of the issue to retire. A failed claim left standing would hold that removal, and
// the row, for good. Nothing of any other issue is touched. The row is fenced by the run and the
// phase entry it was queued at (record.FenceOf, run): an issue that came back to work since stands
// at a later entry, and the row finishes there without acting; one in Legion's work at this entry
// finishes too.
//
// While the check is open the row waits, as that expiry did, until the check is bound to have
// ended its last look (its bound and a look's, workflow.CheckLookBound), and runs once then; the
// check's close makes it due sooner (workflow's rearmRetentionEnd). The wait is a checkOwed, whose
// retry is written under a lock on the check (the outbox's retryAfterCheck), so a close between
// this read and that write is not lost. It waits as well while a retro after a close holds the
// issue (retroHold): its own retro after its close, whose agent's claim and pod are the issue's
// own, and the wake of a retro's finding the issue takes as a gate root, whose architect's claim a
// retirement here would end before that wake could bring it back.
func (r *outbox) retentionEnd(ctx context.Context, row record.OutboxRow, payload record.RetentionEnd) error {
	if r.supervisor == nil {
		return errors.New("retention end executor has no claim supervisor")
	}
	// Read the holds in fact order, not while a close that opens a retro or check is committing.
	// Retention does not reserve cleanup or close the lifecycle. A start queued by a later fact
	// runs after this row on the issue's lifecycle lane and can relaunch a retired claim.
	var issue *record.Issue
	err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := treelifecycle.Serialize(ctx, tx); err != nil {
			return err
		}
		var err error
		issue, err = r.retentionReady(ctx, tx, row)
		return err
	})
	if err != nil || issue == nil {
		return err
	}
	if err := r.retireStoppedClaims(ctx, row.Issue, "the end of its issue's retention"); err != nil {
		return err
	}
	r.forgetIdleRelease(ctx, row.Issue)
	if err := r.removeRetainedWorkspace(ctx, *issue); err != nil {
		return err
	}
	r.log.Info("outbox retention end: the issue's suspended and failed claims retired, its idle release's decline forgotten and its workspace removed", "row", row.ID, "issue", issue.Key,
		"generation", payload.Generation, "entry", payload.Entry)
	return nil
}

// retentionReady returns the issue if its retention can end, nil if the row should do nothing,
// and a wait if a hold still stands. Its caller holds the fact serializer.
func (r *outbox) retentionReady(ctx context.Context, tx pgx.Tx, row record.OutboxRow) (*record.Issue, error) {
	issue, err := r.records.Issue(ctx, tx, row.Issue)
	if err != nil || issue == nil {
		return nil, err
	}
	if record.InLegionsWork(*issue) {
		r.log.Info("outbox retention end of an issue back in Legion's work; finished without acting", "row", row.ID, "issue", issue.Key,
			"status", issue.Status, "phase", issue.Phase)
		return nil, nil
	}
	if until := issue.RetainedUntil; until != nil && r.now().Before(*until) {
		return nil, wait.Errorf("the retention of %s ends at %s", issue.Key, until.UTC().Format(time.RFC3339))
	}
	check, err := r.records.ProductionCheck(ctx, tx, row.Issue)
	if err != nil {
		return nil, err
	}
	if check != nil && check.Open() {
		bound := check.BoundAt.Add(workflow.CheckLookBound)
		return nil, checkOwed{issue: issue.Key, error: wait.Until(bound, fmt.Sprintf(
			"the retention of %s ends after the production check it owes, bound to end its last look by %s",
			issue.Key, bound.UTC().Format(time.RFC3339)))}
	}
	until, held, err := r.retroHold(ctx, tx, *issue)
	if err != nil {
		return nil, err
	}
	if held {
		return nil, wait.Until(until, fmt.Sprintf("the retention of %s ends after the retro after a close that holds it, by %s",
			issue.Key, until.UTC().Format(time.RFC3339)))
	}
	return issue, nil
}

// checkOwed is the wait of a row on its issue's open production check, until the moment its
// error names (wait.Until): the outbox writes its retry under a share lock on the check's row
// (retryAfterCheck), where an ordinary wait's retry is written with no read.
type checkOwed struct {
	issue string
	error
}

func (c checkOwed) Unwrap() error { return c.error }

// removeRetainedWorkspace removes issue's workspace on the daemon's own host at the end of its
// retention (retentionEnd), which is what reads the issue's retained_until: a runtime that
// provisions each pod's workspace itself holds none here (podsProvision). It waits until every
// claim of the issue has retired — a claim whose retirement the runtime refused still runs there
// — and then forgets the workspace in the shared clone under the issue's turn and the clone's
// store lock, in the order a provision takes them (provisionWorkspace), so it never runs under
// that issue's provision, and removes the reviewer's own clone of the issue with it
// (workspace.RemoveReviewClone). A retired claim's relaunch provisions the workspace again, and a
// reviewer's its clone (ensureReviewClone).
func (r *outbox) removeRetainedWorkspace(ctx context.Context, issue record.Issue) error {
	if r.podsProvision() || issue.RetainedUntil == nil {
		return nil
	}
	for _, role := range claim.Roles {
		token, err := claim.NewToken(r.project, issue.Key, role)
		if err != nil {
			return fmt.Errorf("derive claim of %s: %w", issue.Key, err)
		}
		if machine, found := r.supervisor.Machine(token); found && machine.Claim().State != supervise.StateRetired {
			return wait.Errorf("the removal of %s's workspace waits for claim %s (%s) to retire", issue.Key, token, machine.Claim().State)
		}
	}
	repo, err := issue.Repository()
	if err != nil {
		return fmt.Errorf("locate the workspace of %s: %w", issue.Key, err)
	}
	working, err := workspace.Location(r.stateDir, repo, issue.Key)
	if err != nil {
		return fmt.Errorf("locate the workspace of %s: %w", issue.Key, err)
	}
	issueTurn, releaseIssue := r.provisions.issues.take(working.Dir)
	defer releaseIssue()
	issueTurn.Lock()
	defer issueTurn.Unlock()
	store, releaseStore := r.provisions.stores.take(working.Clone)
	defer releaseStore()
	if err := r.remove(ctx, working, store); err != nil {
		return fmt.Errorf("remove the workspace of %s: %w", issue.Key, err)
	}
	// The reviewer's own clone goes with the workspace, under the same turn: it is the issue's,
	// and a reviewer relaunched after this provisions it again (ensureReviewClone).
	review, err := workspace.ReviewLocation(r.stateDir, repo, issue.Key)
	if err != nil {
		return fmt.Errorf("locate the review clone of %s: %w", issue.Key, err)
	}
	if err := workspace.RemoveReviewClone(review); err != nil {
		return fmt.Errorf("remove the review clone of %s: %w", issue.Key, err)
	}
	return nil
}
