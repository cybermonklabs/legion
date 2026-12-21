package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// conflictConfirm runs the second read of a head a first read found conflicting with its base
// (record.ConflictConfirm, dispatch://INFRA-4374 R2). GitHub computes mergeability in a background
// job and can answer CONFLICTING about a base it has not caught up with, so the workflow acts on no
// first read: it records it (record.PullRequest.ConflictRead) and queues this row a minute after it
// (workflow's mergeability, conflictConfirmWait). The row reads the pull request again, and the
// workflow decides on the answer, as on every read's: CONFLICTING about the same head and base
// branch confirms the conflict, which R0 then decides on with the base's rules this read carries,
// and MERGEABLE releases the first read.
//
// Each attempt first reads, in one read-only transaction, the issue and the row of the pull request
// the payload names by its repository and number, whichever task's it is
// (record.Store.PullRequestRowByNumber, record.ConflictConfirm.RepoOf), a row of another issue read
// as none, and finishes the row without reading GitHub, with one line naming why, once the pull
// request is not open at the row's head or the record no longer holds the row's first read, of
// that head and made at the row's FirstReadAt (conflictReadLeft): a later read already
// confirmed or released it, a new head left it behind, or it was released and a later read of the
// same head made a newer first read with a row of its own, and a second read of it would decide
// nothing. Otherwise it reads the pull request once, bounded by issueRead as the per-issue read
// bounds its own. A merged answer records the merge and ends the read. An open newer head is
// followed before applyMergeability judges it, so a conflict there starts its own first read.
// Each fact's event id names the row and attempt; a retry applies no answer twice.
// A failed read, or GitHub's UNKNOWN (`mergeable: null`, its job still running), is read again
// after the runtime's wait, or GitHub's Retry-After when that is longer (readAgainAfter), up to mergeStateLadderReads
// attempts in all, as the merge-queue read reads its pull request (mergeQueueRead). The bound is
// on attempts, each making at most one read. When the last attempt's read failed or still
// answered UNKNOWN, the row applies intake.ConflictConfirmDone (Unread for a failed read), naming
// the first read by its head and its time, which releases that first read so that the next read
// that finds the head conflicting starts the two reads again, and then hands the pull request, as
// this attempt read the record (on the base GitHub's answer names, when it answered: followed), to
// the runtime's merge-state reader to follow as it follows a climb that ended on `unknown`
// (queueMergeStateFollow, the reads of its base's batch, followBase, dispatch://INFRA-4374 R4),
// with no read of the record between the two. Without those reads the record would read whatever
// the last attempt left for as long as GitHub takes, and nothing would read the head again until
// its next event. A last read that failed starts them too, since the record then follows GitHub
// no better. Their CONFLICTING answer is applied as every read's is, so it records a first
// conflicting read of the head and queues a new row of this kind.
//
// The read, its apply, the wait and the follow are the runtime's, which attach gives the outbox:
// an outbox a test builds by hand has none of them, and the row fails with an error that names the
// missing read rather than reading nothing.
func (r *outbox) conflictConfirm(ctx context.Context, row record.OutboxRow, payload record.ConflictConfirm) error {
	if r.readPullRequest == nil || r.followHead == nil || r.readMergeabilityAnswer == nil || r.applyMergeabilityAnswer == nil || r.mergeStateWait == nil || r.queueMergeStateFollow == nil {
		return errors.New("conflict confirm executor has no read of a pull request from GitHub")
	}
	var issue *record.Issue
	var pr *record.PullRequest
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if issue, err = r.records.Issue(ctx, tx, row.Issue); err != nil || issue == nil {
			return err
		}
		if pr, err = r.records.PullRequestRowByNumber(ctx, tx, payload.RepoOf(issue.GitHubRepo), payload.Number); err != nil {
			return err
		}
		if pr != nil && pr.Issue != row.Issue {
			pr = nil
		}
		return nil
	}); err != nil {
		return fmt.Errorf("read the record of %s: %w", row.Issue, err)
	}
	attributes := []any{"row", row.ID, "issue", row.Issue, "repo", payload.Repo, "pullRequest", payload.Number, "head", payload.Head}
	if left := conflictReadLeft(issue, pr, payload); left != "" {
		r.log.Info("outbox conflict confirm finished without a read", append(attributes, "why", left)...)
		return nil
	}
	attempt := row.Attempts + 1
	bounded, cancel := context.WithTimeout(ctx, issueRead)
	github, pull, failed := r.readPullRequest(bounded, *pr)
	cancel()
	readAt := r.now().UTC()
	attributes = append(attributes, "attempt", attempt, "attempts", mergeStateLadderReads)
	if failed == nil {
		answerAt := readAt
		if !pull.Merged {
			current, err := r.followHead(ctx, github, *pr, pull)
			if err != nil {
				r.log.Warn("follow the head GitHub shows for a conflict confirm; this read judges it at the recorded head",
					"repo", pr.Repo, "pullRequest", pr.Number, "issue", pr.Issue, "error", err)
			}
			pr = &current
			pull, answerAt = r.readMergeabilityAnswer(ctx, *pr, pull, answerAt)
		}
		if pull.Merged {
			r.log.Info("outbox conflict confirm: GitHub answered merged; the merge is applied",
				append(attributes, "readHead", pull.Head.SHA, "base", pull.Base.Ref, "mergeCommit", pull.MergeCommitSHA, "mergedAt", pull.MergedAt)...)
			commits, err := readMergedHeadCommits(ctx, r.log, r.recordedHeadCommits, pr.Repo, pr.Number, pull.Head.SHA)
			if err != nil {
				return err
			}
			if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("conflict-confirm-merged:%s:%d:%d", row.Issue, row.ID, attempt),
				intake.PullRequestMerged{Repo: pr.Repo, Number: pr.Number, MergeSHA: pull.MergeCommitSHA,
					HeadSHA: pull.Head.SHA, Base: pull.Base.Ref, MergedAt: pull.MergedAt, Commits: commits}, r.handlers...); err != nil {
				return fmt.Errorf("apply the merge from the second read of %s's pull request #%d: %w", row.Issue, payload.Number, err)
			}
			return nil
		}
		applied, err := r.applyMergeabilityAnswer(ctx, github, *pr, pull, answerAt, fmt.Sprintf("conflict-confirm:%s:%d:%d", row.Issue, row.ID, attempt))
		if err != nil {
			return fmt.Errorf("apply the second read of %s's pull request #%d: %w", row.Issue, payload.Number, err)
		}
		// What was applied decides, which is GitHub's later GraphQL answer when the REST read
		// answered `blocked` and MERGEABLE (readMergeabilityAnswer).
		attributes = append(attributes, "mergeable", string(applied.Mergeable), "mergeState", string(applied.MergeState), "readHead", applied.HeadSHA)
		if applied.Mergeable != record.MergeabilityUnknown {
			r.log.Info("outbox conflict confirm: GitHub answered; the workflow decides on the answer", attributes...)
			return nil
		}
	}
	if attempt < mergeStateLadderReads {
		delay := r.readAgainAfter(failed)
		if failed != nil {
			r.log.Warn("outbox conflict confirm: the read of GitHub failed; it reads again", append(attributes, "wait", delay, "error", failed)...)
		} else {
			r.log.Info("outbox conflict confirm: GitHub answered unknown; it reads again", append(attributes, "wait", delay)...)
		}
		return wait.Until(readAt.Add(delay), fmt.Sprintf("the second read of %s's pull request #%d reads GitHub again in %s, after attempt %d of %d read no answer that decides: %v",
			row.Issue, payload.Number, delay, attempt, mergeStateLadderReads, readOutcome(failed)))
	}
	if failed != nil {
		r.log.Error("outbox conflict confirm: the read of the last attempt failed; the first read is released and the merge state reads follow the head", append(attributes, "error", failed)...)
	} else {
		r.log.Info("outbox conflict confirm: GitHub answered unknown at the last attempt; the first read is released and the merge state reads follow the head", attributes...)
	}
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("conflict-confirm-done:%s:%d", row.Issue, row.ID),
		intake.ConflictConfirmDone{Issue: row.Issue, Repo: pr.Repo, Number: payload.Number, Head: payload.Head, FirstReadAt: payload.FirstReadAt, Unread: failed != nil}, r.handlers...); err != nil {
		return fmt.Errorf("apply the end of the second read of %s's pull request %s#%d: %w", row.Issue, pr.Repo, payload.Number, err)
	}
	follow := followed(*pr, pull)
	r.queueMergeStateFollow(&follow)
	return nil
}

// readOutcome is what a read that decided nothing came to, for the wait a read row records: the
// error of a read that failed, or GitHub's unknown.
func readOutcome(failed error) any {
	if failed != nil {
		return failed
	}
	return "GitHub answered unknown"
}

// readAgainAfter is how long a read row waits before it reads GitHub again after an attempt that
// decided nothing (conflictConfirm, mergeQueueRead): the runtime's wait (mergeStateWait), or the
// Retry-After of GitHub's rate limit when failed carries one that is longer.
func (r *outbox) readAgainAfter(failed error) time.Duration {
	after, _ := githubrest.RetryAfter(failed)
	return max(r.mergeStateWait(), after)
}

// conflictReadLeft says why the second read of payload's head reads nothing, "" while it reads: the
// record holds the issue and its pull request payload.Number, open at payload.Head, with the first
// conflicting read the row was queued for (record.PullRequest.ConflictRead), of that head and made
// at payload.FirstReadAt. Both times come back from jsonb as they were written, to the nanosecond.
func conflictReadLeft(issue *record.Issue, pr *record.PullRequest, payload record.ConflictConfirm) string {
	switch {
	case issue == nil:
		return "the issue is not recorded"
	case pr == nil:
		return fmt.Sprintf("the record holds no pull request #%d for the issue", payload.Number)
	case pr.State != record.PullRequestOpen:
		return fmt.Sprintf("the pull request is %s", pr.State)
	case pr.HeadSHA != payload.Head:
		return fmt.Sprintf("the pull request stands at head %s", pr.HeadSHA)
	case pr.ConflictRead == nil:
		return "a later read confirmed or released the first read"
	case pr.ConflictRead.Head != payload.Head:
		return fmt.Sprintf("the first read the record holds is of head %s", pr.ConflictRead.Head)
	case !pr.ConflictRead.At.Equal(payload.FirstReadAt):
		return fmt.Sprintf("the first read the record holds was made at %s, not at %s, the first read this row reads again",
			pr.ConflictRead.At.UTC().Format(time.RFC3339Nano), payload.FirstReadAt.UTC().Format(time.RFC3339Nano))
	}
	return ""
}
