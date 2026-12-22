package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// stackedCarryRead runs a stacked carry read (record.StackedCarryRead): the merge of an issue's
// task that merges into its default branch queued it for a done issue whose production check
// waits on a branch of another task of that issue (workflow's readStackedCarry). Where the issue
// and its wait still stand as queued, its fact opens that check or tells the architect the merge
// is not shown to hold the change (intake.StackedCarryReadDone, workflow's stackedCarryRead).
//
// Each attempt first reads the row's issue, and finishes the row without reading GitHub where the
// record holds no such issue or one whose stacked waits can open no check
// (workflow.StackedWaitsCanOpen), as after a leave at a status other than done: the fact would
// decide nothing. Otherwise it asks GitHub, in the issue's repository with the implement App
// (branchClient), for the compare of the waiting merge's commit with the head of the pull request
// that merged into the default branch, the ancestry read the join makes of its inputs
// (taskBranch): ahead or identical where that head holds the commit. A read that fails, or answers
// a status GitHub does not define, is
// read again after the runtime's wait, or after GitHub's Retry-After when that is longer
// (readAgainAfter), up to mergeStateLadderReads attempts in all; the last attempt applies its
// failure in the fact (Unread), so the architect is told whatever GitHub does. The fact is applied
// under an event id that names the row, so a row run again after its
// finish was lost applies it once. The wait is the runtime's, which attach gives the outbox: an
// outbox a test builds by hand has none, and the row fails with an error that names it.
func (r *outbox) stackedCarryRead(ctx context.Context, row record.OutboxRow, payload record.StackedCarryRead) error {
	if r.mergeStateWait == nil {
		return errors.New("stacked carry read executor has no wait between reads of GitHub")
	}
	var issue *record.Issue
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, err = r.records.Issue(ctx, tx, row.Issue)
		return err
	}); err != nil {
		return fmt.Errorf("read the record of %s: %w", row.Issue, err)
	}
	merged := fmt.Sprintf("%s#%d", payload.Repo, payload.Number)
	if issue == nil || !workflow.StackedWaitsCanOpen(*issue) {
		r.log.Info("outbox stacked carry read finished: the issue is not closed as done, so nothing is read",
			"row", row.ID, "issue", row.Issue, "merged", merged, "base", payload.Base)
		return nil
	}
	attempt := row.Attempts + 1
	status, err := r.compareStackedCarry(ctx, *issue, payload)
	unread := ""
	if err != nil {
		if attempt < mergeStateLadderReads {
			delay := r.readAgainAfter(err)
			r.log.Warn("outbox stacked carry read: the compare of GitHub failed; it reads again",
				"row", row.ID, "issue", row.Issue, "merged", merged, "commit", payload.Commit, "head", payload.Head,
				"attempt", attempt, "attempts", mergeStateLadderReads, "wait", delay, "err", err)
			return wait.Until(r.now().UTC().Add(delay), fmt.Sprintf("the stacked carry read of %s reads GitHub again in %s, after attempt %d of %d failed: %v",
				row.Issue, delay, attempt, mergeStateLadderReads, err))
		}
		status, unread = "", err.Error()
		r.log.Error("outbox stacked carry read: the compare of the last attempt failed; the fact carries the failure",
			"row", row.ID, "issue", row.Issue, "merged", merged, "commit", payload.Commit, "head", payload.Head, "attempts", mergeStateLadderReads, "err", err)
	} else {
		r.log.Info("outbox stacked carry read: GitHub compared the waiting merge with the merge into the default branch",
			"row", row.ID, "issue", row.Issue, "merged", merged, "commit", payload.Commit, "head", payload.Head, "status", status)
	}
	fact := intake.StackedCarryReadDone{Issue: row.Issue, Repo: payload.Repo, Branch: payload.Branch, Base: payload.Base, After: payload.After,
		Commit: payload.Commit, Number: payload.Number, Head: payload.Head, Status: status, Unread: unread}
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("stacked-carry-read:%s:%d", row.Issue, row.ID), fact, r.handlers...); err != nil {
		return fmt.Errorf("apply the stacked carry read of %s after the merge of %s: %w", row.Issue, merged, err)
	}
	return nil
}

// compareStackedCarry is GitHub's compare of payload's waiting merge commit with the head of the
// pull request that may carry it, bounded by branchRowTimeout, since the row's context has no deadline: one of
// the four statuses GitHub defines, or an error.
func (r *outbox) compareStackedCarry(ctx context.Context, issue record.Issue, payload record.StackedCarryRead) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, branchRowTimeout)
	defer cancel()
	github, _, err := r.branchClient(ctx, issue)
	if err != nil {
		return "", err
	}
	comparison, err := github.Compare(ctx, payload.Commit, payload.Head)
	if err != nil {
		return "", fmt.Errorf("compare %s with %s: %w", payload.Commit, payload.Head, err)
	}
	switch comparison.Status {
	case "ahead", "identical", "behind", "diverged":
		return comparison.Status, nil
	}
	return "", fmt.Errorf("compare %s with %s: GitHub answered the unknown status %q", payload.Commit, payload.Head, comparison.Status)
}
