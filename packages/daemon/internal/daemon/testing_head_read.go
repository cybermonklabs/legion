package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// testingHeadRead makes sure the testing move of the workflow core gets the read of the pull
// request it waits on (record.TestingHeadRead): the tester tested payload.Tested while the record
// held the pull request open at another head, and the move sends the work back for that other head
// only on a GitHub read of the pull request answered after the tester's report. The core asks for
// this row at the report or at a move of the head, due a little later, so the read the report or the
// head move asks for of its own decides first as a rule.
//
// Each attempt first reads, in one read-only transaction, the issue and the row of the pull request
// the payload names by its repository and number, a row of another issue read as none, and finishes
// the row without reading GitHub, with one line naming why, once the issue no longer stands in
// testing, the pull request is not open, it stands at the tested head, or a read of it was answered
// after the report (record.PullRequest.StateReadAt): the move has what it waits for, or waits for
// nothing this read can give. Otherwise it reads the pull request once, bounded by issueRead, as
// conflictConfirm reads it: a merged answer records the merge and ends the read; an open newer head
// is followed (followHead) before the answer is applied (applyMergeabilityAnswer), whose read the
// workflow core decides the move again on. Each answer's event id names the row and the attempt,
// and the event id of the read's end names the row, so a retry applies no answer twice. A read that
// fails, or a head GitHub shows that the follow fails to record, is read again after
// readAgainAfter, up to mergeStateLadderReads attempts in all. When the last attempt fails, the row
// applies intake.TestingHeadUnread, on which the core tells the architect where the move still
// waits for the head, and hands the pull request to the runtime's merge-state reader to follow
// (queueMergeStateFollow), so a later read can still decide.
//
// The read, its apply, the wait and the follow are the runtime's, which attach gives the outbox:
// an outbox a test builds by hand has none of them, and the row fails with an error that names the
// missing read rather than reading nothing.
func (r *outbox) testingHeadRead(ctx context.Context, row record.OutboxRow, payload record.TestingHeadRead) error {
	if r.readPullRequest == nil || r.followHead == nil || r.readMergeabilityAnswer == nil || r.applyMergeabilityAnswer == nil || r.mergeStateWait == nil || r.queueMergeStateFollow == nil {
		return errors.New("testing head read executor has no read of a pull request from GitHub")
	}
	var issue *record.Issue
	var pr *record.PullRequest
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if issue, err = r.records.Issue(ctx, tx, row.Issue); err != nil || issue == nil {
			return err
		}
		if pr, err = r.records.PullRequestRowByNumber(ctx, tx, payload.Repo, payload.Number); err != nil {
			return err
		}
		if pr != nil && pr.Issue != row.Issue {
			pr = nil
		}
		return nil
	}); err != nil {
		return fmt.Errorf("read the record of %s: %w", row.Issue, err)
	}
	attributes := []any{"row", row.ID, "issue", row.Issue, "repo", payload.Repo, "pullRequest", payload.Number, "tested", payload.Tested,
		"completedAt", payload.CompletedAt}
	if left := testingHeadReadLeft(issue, pr, payload); left != "" {
		r.log.Info("outbox testing head read finished without a read", append(attributes, "why", left)...)
		return nil
	}
	attempt := row.Attempts + 1
	bounded, cancel := context.WithTimeout(ctx, issueRead)
	github, pull, failed := r.readPullRequest(bounded, *pr)
	cancel()
	readAt := r.now().UTC()
	attributes = append(attributes, "attempt", attempt, "attempts", mergeStateLadderReads)
	if failed == nil && !pull.Merged {
		current, err := r.followHead(ctx, github, *pr, pull)
		pr = &current
		if err != nil {
			failed = fmt.Errorf("follow head %s GitHub shows for %s#%d: %w", pull.Head.SHA, pr.Repo, pr.Number, err)
		}
	}
	if failed == nil {
		answerAt := readAt
		if !pull.Merged {
			pull, answerAt = r.readMergeabilityAnswer(ctx, *pr, pull, answerAt)
		}
		if pull.Merged {
			r.log.Info("outbox testing head read: GitHub answered merged; the merge is applied",
				append(attributes, "readHead", pull.Head.SHA, "base", pull.Base.Ref, "mergeCommit", pull.MergeCommitSHA, "mergedAt", pull.MergedAt)...)
			if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("testing-head-read-merged:%s:%d:%d", row.Issue, row.ID, attempt),
				intake.PullRequestMerged{Repo: pr.Repo, Number: pr.Number, MergeSHA: pull.MergeCommitSHA,
					HeadSHA: pull.Head.SHA, Base: pull.Base.Ref, MergedAt: pull.MergedAt}, r.handlers...); err != nil {
				return fmt.Errorf("apply the merge from the testing head read of %s's pull request #%d: %w", row.Issue, payload.Number, err)
			}
			return nil
		}
		applied, err := r.applyMergeabilityAnswer(ctx, github, *pr, pull, answerAt, fmt.Sprintf("testing-head-read:%s:%d:%d", row.Issue, row.ID, attempt))
		if err != nil {
			return fmt.Errorf("apply the testing head read of %s's pull request #%d: %w", row.Issue, payload.Number, err)
		}
		r.log.Info("outbox testing head read: GitHub answered; the workflow core decides the testing move on it",
			append(attributes, "readHead", applied.HeadSHA, "readAt", applied.ReadAt, "mergeable", string(applied.Mergeable))...)
		return nil
	}
	if attempt < mergeStateLadderReads {
		delay := r.readAgainAfter(failed)
		r.log.Warn("outbox testing head read: the read of GitHub failed; it reads again", append(attributes, "wait", delay, "error", failed)...)
		return wait.Until(readAt.Add(delay), fmt.Sprintf("the testing head read of %s's pull request #%d reads GitHub again in %s, after attempt %d of %d failed: %v",
			row.Issue, payload.Number, delay, attempt, mergeStateLadderReads, failed))
	}
	r.log.Error("outbox testing head read: the read of the last attempt failed; the testing move is told and the merge state reads follow the head",
		append(attributes, "error", failed)...)
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("testing-head-unread:%s:%d", row.Issue, row.ID),
		intake.TestingHeadUnread{Issue: row.Issue, Row: row.ID, Wait: payload.TestingWait}, r.handlers...); err != nil {
		return fmt.Errorf("apply the end of the testing head read of %s's pull request %s#%d: %w", row.Issue, payload.Repo, payload.Number, err)
	}
	follow := followed(*pr, pull)
	r.queueMergeStateFollow(&follow)
	return nil
}

// testingHeadReadLeft says why the testing head read of payload reads nothing, "" while it reads:
// the record holds the issue in testing and its pull request payload.Number open at a head other
// than the tested one, with no read of it answered after the tester's report. Both times come back
// from jsonb and from the record to the microsecond the record keeps.
func testingHeadReadLeft(issue *record.Issue, pr *record.PullRequest, payload record.TestingHeadRead) string {
	switch {
	case issue == nil:
		return "the issue is not recorded"
	case issue.Phase != phase.Testing:
		return fmt.Sprintf("the issue stands in %s", issue.Phase)
	case pr == nil:
		return fmt.Sprintf("the record holds no pull request #%d for the issue", payload.Number)
	case pr.State != record.PullRequestOpen:
		return fmt.Sprintf("the pull request is %s", pr.State)
	case pr.HeadSHA == payload.Tested:
		return "the pull request stands at the tested head"
	case pr.StateReadAt.After(payload.CompletedAt):
		return fmt.Sprintf("a read answered at %s, after the tester's completion at %s, decides the move",
			pr.StateReadAt.UTC().Format(time.RFC3339Nano), payload.CompletedAt.UTC().Format(time.RFC3339Nano))
	}
	return ""
}

// testingWaitBound runs the bound of a testing move's wait (record.TestingWaitBound): its one act is
// intake.TestingWaitBound, on which the workflow core tells the architect once where the report the
// row names still waits. The event id names the row (record.TestingWaitBoundEventID), so a retry
// applies it once and the loader no longer reads the row as a pending bound.
func (r *outbox) testingWaitBound(ctx context.Context, row record.OutboxRow, payload record.TestingWaitBound) error {
	_, err := intake.ApplyFact(ctx, r.pool, "outbox", record.TestingWaitBoundEventID(row.Issue, row.ID),
		intake.TestingWaitBound{Issue: row.Issue, Row: row.ID, Wait: payload.TestingWait}, r.handlers...)
	return err
}
