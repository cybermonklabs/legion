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
