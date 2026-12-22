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
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// testingHeadRead drains a pull-request read queued by an earlier workflow runner.
// The current testing move does not ask for one: it judges non-CI checks at the
// tested head and leaves CI to the task's repair and completion rules.
//
// An old row names the task's own pull request, even when another task determines
// the issue phase. Follow a new head before applying the answer. A merged answer
// records the merge instead. Retry an unreadable answer up to the merge-state bound,
// then apply the unread event and let the normal merge-state reader follow it.
//
// The read, its apply, the wait and the follow are the runtime's, which attach gives the outbox:
// an outbox a test builds by hand has none of them, and the row fails with an error that names the
// missing read rather than reading nothing.
func (r *outbox) testingHeadRead(ctx context.Context, row record.OutboxRow, payload record.TestingHeadRead) error {
	if !r.hasPullRequestRead() {
		return errors.New("testing head read executor has no read of a pull request from GitHub")
	}
	var standing phase.Phase
	issue, pr, err := r.issuePullRequestRow(ctx, row.Issue, func(string) string { return payload.Repo }, payload.Number,
		func(ctx context.Context, tx pgx.Tx, pr record.PullRequest) error {
			var err error
			standing, _, _, _, _, err = workflow.StandingOfPullRequest(ctx, r.records, tx, pr)
			return err
		})
	if err != nil {
		return fmt.Errorf("read the record of %s: %w", row.Issue, err)
	}
	attributes := []any{"row", row.ID, "issue", row.Issue, "repo", payload.Repo, "pullRequest", payload.Number, "tested", payload.Tested,
		"completedAt", payload.CompletedAt}
	if left := testingHeadReadLeft(issue, pr, standing, payload); left != "" {
		r.log.Info("outbox testing head read finished without a read", append(attributes, "why", left)...)
		return nil
	}
	attempt := row.Attempts + 1
	github, pull, readAt, failed := r.boundedPullRequestRead(ctx, *pr)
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
			if err := r.applyMergedAnswer(ctx, *pr, pull, fmt.Sprintf("testing-head-read-merged:%s:%d:%d", row.Issue, row.ID, attempt),
				"outbox testing head read: GitHub answered merged; the merge is applied", attributes); err != nil {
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
// the record holds the issue and its pull request payload.Number, whose own task stands in testing
// (standing), open at a head other than the tested one, with no read of it answered after the
// tester's report. Both times come back from jsonb and from the record to the microsecond the
// record keeps.
func testingHeadReadLeft(issue *record.Issue, pr *record.PullRequest, standing phase.Phase, payload record.TestingHeadRead) string {
	switch {
	case issue == nil:
		return "the issue is not recorded"
	case pr == nil:
		return fmt.Sprintf("the record holds no pull request #%d for the issue", payload.Number)
	case standing != phase.Testing:
		return fmt.Sprintf("the pull request's task stands in %s", standing)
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
