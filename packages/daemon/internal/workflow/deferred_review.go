package workflow

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// technicalReviewReadOwed is the rule both the completion and the read scheduler use.
func (e *Engine) technicalReviewReadOwed(issue record.Issue, reviewer record.PhaseRow, pr *record.PullRequest) bool {
	if e.cfg.ReadMergeState == nil || issue.Phase != phase.Reviewing || !record.InWorkflow(issue) || !classify.ReviewedConflictingHead(&reviewer, pr) {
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
	if decision.Refused == "" && decision.State == "" && decision.StuckAsked == nil {
		row.Decision = nil
	}
	return e.store.PutPhase(ctx, tx, row)
}

// finishDeferredReview consumes the wait in the transaction that sends its notice. An open
// merge request takes the notice's place. A lingering tree leaves the notice pending. s is the
// scope of the task whose round the wait is of, the one pr's facts are read on (pullRequestScope).
func (e *Engine) finishDeferredReview(ctx context.Context, tx pgx.Tx, s TaskScope, row record.PhaseRow, pr *record.PullRequest, by string) error {
	issue := s.issue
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
	pulls, err := e.roundPullsAt(ctx, tx, s, pr)
	if err != nil {
		return err
	}
	decision := reviewDecisionCopy(row.Decision)
	decision.DeferredStuck = nil
	row.Decision = &decision
	return e.tellStuckReview(ctx, tx, issue, row, e.reviewRound(issue, row, pulls), pr, by)
}

// tellStuckReview records the escalation and its message in the same transaction.
func (e *Engine) tellStuckReview(ctx context.Context, tx pgx.Tx, issue record.Issue, row record.PhaseRow, r round, pr *record.PullRequest, by string) error {
	decision := reviewDecisionCopy(row.Decision)
	told := 0
	if decision.StuckAsked != nil && decision.StuckAsked.Head == r.head {
		told = decision.StuckAsked.Told
	}
	if told == 0 {
		decision.StuckAsked = &record.StuckAsk{Head: r.head, Told: 1}
		row.Decision = &decision
		if err := e.store.PutPhase(ctx, tx, row); err != nil {
			return err
		}
		if by == "" || !recordsSteps(issue) {
			return nil
		}
		reviewer, err := rowWorker(issue, claim.RoleReviewer, row)
		if err != nil || reviewer == "" {
			return err
		}
		number := 0
		if pr != nil {
			number = pr.Number
		}
		body := fmt.Sprintf("Your review round on pull request #%d has no review that decides it. Submit an APPROVE of %s or a REQUEST_CHANGES. If you cannot decide, write a new handoff and complete again: the daemon then tells your architect.", number, r.head)
		if decision.Refused != "" {
			body += " A review was set aside: " + decision.Refused
		}
		return e.enqueue(ctx, tx, issue.Key, record.RoleMessage{Role: string(reviewer), Body: body,
			Wake: &record.RoleMessageWake{Generation: issue.Generation, Phase: phase.Reviewing}})
	}
	if told != 1 || by != byCompletion {
		return nil
	}
	decision.StuckAsked = &record.StuckAsk{Head: r.head, Told: 2}
	row.Decision = &decision
	if err := e.store.PutPhase(ctx, tx, row); err != nil {
		return err
	}
	return e.notice(ctx, tx, issue.Key, record.Notice{Kind: "review-stuck", Role: claim.RoleReviewer, Phase: phase.Reviewing,
		Summary: by, Reason: r.reason})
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
