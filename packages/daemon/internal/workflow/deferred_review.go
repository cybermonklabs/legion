package workflow

import (
	"context"
	"slices"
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
	return e.tellStuckReview(ctx, tx, issue, row, e.reviewRound(issue, row, pr), by)
}

// tellStuckReview tells the architect a stuck review round, in a notice whose summary is by and
// whose topic is the topic of the claim of the worker on the reviewer's step whose round it is,
// read from that step's own row, reviewer (record.StepClaim), which the architect asks the decision
// on.
func (e *Engine) tellStuckReview(ctx context.Context, tx pgx.Tx, issue record.Issue, reviewer record.PhaseRow, r round, by string) error {
	token, err := stepClaimOf(issue, reviewer)
	if err != nil {
		return err
	}
	return e.notice(ctx, tx, issue.Key, record.Notice{Kind: "review-stuck", Role: claim.RoleReviewer, Phase: phase.Reviewing,
		Summary: by, Reason: r.reason, Topic: notify.RoleTopicPrefix + string(token)})
}

// HasDeferredReviewDue lets the daemon skip an entry sweep when no review needs it.
func HasDeferredReviewDue(ctx context.Context, tx pgx.Tx, records record.Store, project string, at time.Time) (bool, error) {
	return records.HasDeferredReviewRows(ctx, tx, project, deferredReviewCutoff(at))
}

func deferredReviewCutoff(at time.Time) time.Time {
	return at.Add(-classify.NullMergeableTellAfter)
}

// expireDeferredReviews runs on the entry sweep. GitHub need not give an answer, and
// neither the wait nor its deadline is lost on restart. Each due row is the reviewer's latest row in
// one task (record.Store.DeferredReviewRows), judged against that task's own pull request among the
// issue's rows (record.Store.TaskPullRequestRowsOf, pullRequestOfTaskIn on the row's step task: ""
// for a run with no plan rows, whose pull request is the issue's own), never the pull request of
// another task.
func (e *Engine) expireDeferredReviews(ctx context.Context, tx pgx.Tx) error {
	due, err := e.store.DeferredReviewRows(ctx, tx, e.cfg.Project, deferredReviewCutoff(e.now()))
	if err != nil || len(due) == 0 {
		return err
	}
	keys := make([]string, 0, len(due))
	for _, row := range due {
		if !slices.Contains(keys, row.Issue) {
			keys = append(keys, row.Issue)
		}
	}
	issues, err := e.store.IssuesOf(ctx, tx, e.cfg.Project, keys)
	if err != nil {
		return err
	}
	byKey := make(map[string]*record.Issue, len(issues))
	keys = keys[:0]
	for i := range issues {
		if record.InWorkflow(issues[i]) {
			byKey[issues[i].Key] = &issues[i]
			keys = append(keys, issues[i].Key)
		}
	}
	pulls, err := e.store.TaskPullRequestRowsOf(ctx, tx, keys)
	if err != nil {
		return err
	}
	for _, row := range due {
		issue := byKey[row.Issue]
		var pr *record.PullRequest
		if task, named := record.TaskOf(row.StepTask); named {
			pr = pullRequestOfTaskIn(pulls[row.Issue], task)
		} else {
			pr = pullRequestNamingNoTaskIn(pulls[row.Issue])
		}
		if issue == nil || !record.InWorkflow(*issue) || deferredReviewOf(row, pr) == nil {
			if err := e.clearDeferredReview(ctx, tx, row); err != nil {
				return err
			}
			continue
		}
		if err := e.finishDeferredReview(ctx, tx, *issue, row, pr, "the wait for a merge-state answer expired"); err != nil {
			return err
		}
	}
	return nil
}
