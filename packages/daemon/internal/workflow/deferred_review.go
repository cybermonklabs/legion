package workflow

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// technicalReviewReadOwed is the rule both the completion and the read scheduler use.
func (e *Engine) technicalReviewReadOwed(issue record.Issue, reviewer record.PhaseRow, pr *record.PullRequest) bool {
	if reviewer.Role != claim.RoleReviewer || e.cfg.ReadMergeState == nil || !issue.ReviewOpen() || !record.InWorkflow(issue) || !classify.ReviewedConflictingHead(&reviewer, pr) {
		return false
	}
	_, owed := record.OwedMergeForward(*pr, issue.Phase)
	return !owed
}

func reviewDecisionCopy(decision *record.ReviewDecision) record.ReviewDecision {
	if decision != nil {
		return *decision
	}
	return record.ReviewDecision{}
}

func deferredReviewOf(row record.PhaseRow, pr *record.PullRequest) *record.DeferredReviewStuck {
	if row.Decision == nil || pr == nil || pr.State != record.PullRequestOpen {
		return nil
	}
	waiting := row.Decision.DeferredStuck
	if waiting == nil || waiting.Repo != pr.Repo || waiting.Number != pr.Number || waiting.Head != pr.HeadSHA ||
		waiting.HandoffRecord != row.HandoffRecord || waiting.HandoffVersion != row.HandoffVersion {
		return nil
	}
	return waiting
}

func (e *Engine) clearDeferredReview(ctx context.Context, tx pgx.Tx, row record.PhaseRow) error {
	decision := *row.Decision
	decision.DeferredStuck = nil
	row.Decision = &decision
	if decision.Refused == "" && decision.State == "" {
		row.Decision = nil
	}
	return e.store.PutPhase(ctx, tx, row)
}

// finishDeferredReview consumes the wait in the transaction that sends its notice. An open
// merge request takes the notice's place. A lingering tree leaves the notice pending.
func (e *Engine) finishDeferredReview(ctx context.Context, tx pgx.Tx, issue record.Issue, row record.PhaseRow, pr *record.PullRequest, by string) error {
	if !record.InWorkflow(issue) {
		return nil
	}
	if _, owed := record.OwedMergeForward(*pr, issue.Phase); owed {
		return e.clearDeferredReview(ctx, tx, row)
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
		return err
	}
	if err := e.clearDeferredReview(ctx, tx, row); err != nil {
		return err
	}
	return e.tellStuckReview(ctx, tx, issue, e.reviewRound(issue, row, pr), by)
}

// tellStuckReview tells the architect a stuck review round, in a notice whose summary is by and
// whose topic is the topic of the claim of the worker on the reviewer's step (stepWorker).
// With no reviewer claim, the notice has no topic.
func (e *Engine) tellStuckReview(ctx context.Context, tx pgx.Tx, issue record.Issue, r round, by string) error {
	reviewer, err := e.stepWorker(ctx, tx, issue, claim.RoleReviewer, nil)
	if err != nil {
		return err
	}
	var topic string
	if reviewer != "" {
		topic = notify.RoleTopicPrefix + string(reviewer)
	}
	return e.notice(ctx, tx, issue.Key, record.Notice{Kind: "review-stuck", Role: claim.RoleReviewer, Phase: phase.Reviewing,
		Summary: by, Reason: r.reason, Topic: topic})
}

// HasDeferredReviewDue lets the daemon skip an entry sweep when no review needs it.
func HasDeferredReviewDue(ctx context.Context, tx pgx.Tx, records record.Store, project string, at time.Time) (bool, error) {
	reviews, err := deferredReviews(ctx, tx, records, project, at)
	if err != nil {
		return false, err
	}
	for i := range reviews {
		if !reviews[i].skip {
			return true, nil
		}
	}
	return false, nil
}

func deferredReviewCutoff(at time.Time) time.Time {
	return at.Add(-classify.NullMergeableTellAfter)
}

// A nil issue means clear the wait; skip retains a matching wait for its serial review.
type deferredReview struct {
	row   *record.PhaseRow
	issue *record.Issue
	pr    record.PullRequest
	skip  bool
}

// The gate and sweep must share eligibility: a matching wait in serial testing belongs to the
// serial review that follows, while a dead wait is cleared even there.
func deferredReviews(ctx context.Context, tx pgx.Tx, records record.Store, project string, at time.Time) ([]deferredReview, error) {
	due, err := records.DeferredReviewRows(ctx, tx, project, deferredReviewCutoff(at))
	if err != nil || len(due) == 0 {
		return nil, err
	}
	keys := make([]string, 0, len(due))
	for i := range due {
		keys = append(keys, due[i].Issue)
	}
	issues, err := records.IssuesOf(ctx, tx, project, keys)
	if err != nil {
		return nil, err
	}
	pulls, err := records.PullRequestsOf(ctx, tx, keys)
	if err != nil {
		return nil, err
	}
	byKey := make(map[string]*record.Issue, len(issues))
	for i := range issues {
		byKey[issues[i].Key] = &issues[i]
	}
	reviews := make([]deferredReview, len(due))
	for i := range due {
		review := &reviews[i]
		review.row = &due[i]
		issue := byKey[review.row.Issue]
		review.pr = pulls[review.row.Issue]
		if issue == nil || !record.InWorkflow(*issue) || deferredReviewOf(*review.row, &review.pr) == nil {
			continue
		}
		review.issue, review.skip = issue, !issue.ReviewOpen()
	}
	return reviews, nil
}

// expireDeferredReviews runs on the entry sweep. GitHub need not give an answer, and
// neither the wait nor its deadline is lost on restart.
func (e *Engine) expireDeferredReviews(ctx context.Context, tx pgx.Tx) error {
	reviews, err := deferredReviews(ctx, tx, e.store, e.cfg.Project, e.now())
	if err != nil {
		return err
	}
	for i := range reviews {
		review := &reviews[i]
		if review.skip {
			continue
		}
		if review.issue == nil {
			if err := e.clearDeferredReview(ctx, tx, *review.row); err != nil {
				return err
			}
			continue
		}
		if err := e.finishDeferredReview(ctx, tx, *review.issue, *review.row, &review.pr, "the wait for a merge-state answer expired"); err != nil {
			return err
		}
	}
	return nil
}
