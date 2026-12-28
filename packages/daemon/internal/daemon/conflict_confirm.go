package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/githubrest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/wait"
)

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
			if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("conflict-confirm-merged:%s:%d:%d", row.Issue, row.ID, attempt),
				intake.PullRequestMerged{Repo: pr.Repo, Number: pr.Number, MergeSHA: pull.MergeCommitSHA,
					HeadSHA: pull.Head.SHA, Base: pull.Base.Ref, MergedAt: pull.MergedAt}, r.handlers...); err != nil {
				return fmt.Errorf("apply the merge from the second read of %s's pull request #%d: %w", row.Issue, payload.Number, err)
			}
			return nil
		}
		applied, err := r.applyMergeabilityAnswer(ctx, *pr, pull, answerAt, fmt.Sprintf("conflict-confirm:%s:%d:%d", row.Issue, row.ID, attempt))
		if err != nil {
			return fmt.Errorf("apply the second read of %s's pull request #%d: %w", row.Issue, payload.Number, err)
		}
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

func readOutcome(failed error) any {
	if failed != nil {
		return failed
	}
	return "GitHub answered unknown"
}

func (r *outbox) readAgainAfter(failed error) time.Duration {
	after, _ := githubrest.RetryAfter(failed)
	return max(r.mergeStateWait(), after)
}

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
