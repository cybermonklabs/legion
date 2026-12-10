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

// technicalReviewReadOwed is the rule both the completion and the read scheduler use, of issue
// whose reviewer's step stands at at (the task's standing, TaskScope.at).
func (e *Engine) technicalReviewReadOwed(issue record.Issue, at phase.Phase, reviewer record.PhaseRow, pr *record.PullRequest) bool {
	if e.cfg.ReadMergeState == nil || at != phase.Reviewing || !record.InWorkflow(issue) || !classify.ReviewedConflictingHead(&reviewer, pr) {
		return false
	}
	_, owed := record.OwedMergeForward(*pr, issue, at)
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
// merge request takes the notice's place. A lingering tree leaves the notice pending. s is the
// scope of the task whose round the wait is of, the one pr's facts are read on (pullRequestScope),
// and the phase its reviewer's step stands at is that task's standing (TaskScope.at).
func (e *Engine) finishDeferredReview(ctx context.Context, tx pgx.Tx, s TaskScope, row record.PhaseRow, pr *record.PullRequest, by string) error {
	issue, at := s.issue, s.at()
	if !record.InWorkflow(issue) {
		return nil
	}
	if _, owed := record.OwedMergeForward(*pr, issue, at); owed {
		return e.clearDeferredReview(ctx, tx, row)
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
		return err
	}
	if err := e.clearDeferredReview(ctx, tx, row); err != nil {
		return err
	}
	pulls, err := e.roundPullsAt(ctx, tx, s, pr)
	if err != nil {
		return err
	}
	return e.tellStuckReview(ctx, tx, issue, e.reviewRound(at, row, pulls), by)
}

// tellStuckReview tells the architect a stuck review round, in a notice whose summary is by and
// whose topic is the topic of the claim of the worker on the reviewer's step, the claim of the
// reviewer's open run (issueRoleWorker), which the architect asks the decision on. A reviewer whose
// run has ended, as at a round its review event moved on, works no run, and its topic is its own
// claim's. With no reviewer claim, an issue whose key names none, the notice has no topic.
func (e *Engine) tellStuckReview(ctx context.Context, tx pgx.Tx, issue record.Issue, r round, by string) error {
	reviewer, err := issueRoleWorker(ctx, e.store, tx, issue, claim.RoleReviewer)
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
	return records.HasDeferredReviewRows(ctx, tx, project, deferredReviewCutoff(at))
}

func deferredReviewCutoff(at time.Time) time.Time {
	return at.Add(-classify.NullMergeableTellAfter)
}

// expireDeferredReviews runs on the entry sweep. GitHub need not give an answer, and
// neither the wait nor its deadline is lost on restart.
func (e *Engine) expireDeferredReviews(ctx context.Context, tx pgx.Tx) error {
	due, err := e.store.DeferredReviewRows(ctx, tx, e.cfg.Project, deferredReviewCutoff(e.now()))
	if err != nil || len(due) == 0 {
		return err
	}
	keys := make([]string, 0, len(due))
	for _, row := range due {
		keys = append(keys, row.Issue)
	}
	issues, err := e.store.IssuesOf(ctx, tx, e.cfg.Project, keys)
	if err != nil {
		return err
	}
	byKey := make(map[string]*record.Issue, len(issues))
	for i := range issues {
		byKey[issues[i].Key] = &issues[i]
	}
	for _, row := range due {
		issue := byKey[row.Issue]
		var pr *record.PullRequest
		if issue != nil && row.Decision != nil && row.Decision.DeferredStuck != nil {
			waiting := row.Decision.DeferredStuck
			var readErr error
			pr, readErr = e.store.PullRequestRowByNumber(ctx, tx, waiting.Repo, waiting.Number)
			if readErr != nil {
				return readErr
			}
			if pr != nil && pr.Issue != issue.Key {
				pr = nil
			}
		}
		if issue == nil || !record.InWorkflow(*issue) || deferredReviewOf(row, pr) == nil {
			if err := e.clearDeferredReview(ctx, tx, row); err != nil {
				return err
			}
			continue
		}
		s, err := pullRequestScope(ctx, e.store, tx, *issue, *pr)
		if err != nil {
			return err
		}
		if err := e.finishDeferredReview(ctx, tx, s, row, pr, "the wait for a merge-state answer expired"); err != nil {
			return err
		}
	}
	return nil
}
