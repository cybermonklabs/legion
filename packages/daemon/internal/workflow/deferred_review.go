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
	if e.cfg.ReadMergeState == nil || issue.Phase != phase.Reviewing || !record.InWorkflow(issue) || !classify.ReviewedConflictingHead(&reviewer, pr) {
		return false
	}
	_, owed := record.OwedMergeForward(*pr, issue.Phase)
	return !owed
}

// ConflictReviewer is the reviewer's phases row a read of GitHub's answer for pr weighs a
// conflicting head against (the daemon's conflictingReviewNeedsRollup, which reads
// classify.ReviewedConflictingHead on it), as store holds it in tx, and false where the round it is
// of stands outside reviewing or the record holds no issue of pr. Where claims go by task
// (record.ClaimsByTask: a plan of several tasks) the round is the one of pr's own task
// (pullRequestScopeIn: the task whose branch pr is on, else the task that merges), at the phase
// that task's copy stands in, and the row is the reviewer's where that task stands (taskReviewer),
// as the workflow weighs the conflict it confirms (mergeability): the issue stands at the phase of
// whichever running task comes first, and the reviewer's row now is the row of whichever task's
// reviewer entered last. Otherwise they are the issue's phase and the reviewer's row now
// (record.PhaseRowOf), as for a plan of one task and a run with no plan rows. The plan is read only
// where the issue says claims go by task (record.Issue.ClaimsByTask, which the record reads with
// the issue by record.ClaimsByTask's rule: more than one task of the plan at its generation).
func ConflictReviewer(ctx context.Context, store record.Store, tx pgx.Tx, pr record.PullRequest) (record.PhaseRow, bool, error) {
	issue, err := store.Issue(ctx, tx, pr.Issue)
	if err != nil || issue == nil {
		return record.PhaseRow{}, false, err
	}
	var stored *record.StoredPlan
	if issue.ClaimsByTask {
		if stored, err = store.Plan(ctx, tx, issue.Key, issue.Generation); err != nil {
			return record.PhaseRow{}, false, err
		}
	}
	byTask := record.ClaimsByTask(stored)
	at := issue.Phase
	var s TaskScope
	if byTask {
		if s, err = pullRequestScopeIn(*issue, stored, pr); err != nil {
			return record.PhaseRow{}, false, err
		}
		at = s.issue.Phase
	}
	if at != phase.Reviewing {
		return record.PhaseRow{}, false, nil
	}
	rows, err := store.Phases(ctx, tx, issue.Key)
	if err != nil {
		return record.PhaseRow{}, false, err
	}
	if !byTask {
		return record.PhaseRowOf(rows, claim.RoleReviewer), true, nil
	}
	_, row := taskReviewer(s, rows)
	return row, true, nil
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
	reviewer, err := e.viewWorker(ctx, tx, issue, claim.RoleReviewer)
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
	pulls, err := e.store.PullRequestsOf(ctx, tx, keys)
	if err != nil {
		return err
	}
	byKey := make(map[string]*record.Issue, len(issues))
	for i := range issues {
		byKey[issues[i].Key] = &issues[i]
	}
	plans := make(map[string]*record.StoredPlan)
	for _, row := range due {
		issue := byKey[row.Issue]
		if issue == nil || !record.InWorkflow(*issue) {
			if err := e.clearDeferredReview(ctx, tx, row); err != nil {
				return err
			}
			continue
		}
		view := *issue
		pr := pulls[row.Issue]
		if row.StepTask != "" {
			stored, seen := plans[row.Issue]
			if !seen {
				var err error
				if stored, err = e.store.Plan(ctx, tx, issue.Key, issue.Generation); err != nil {
					return err
				}
				plans[row.Issue] = stored
			}
			s, ok, err := scopeOrNoPlan(*issue, stored, row.StepTask)
			if err != nil {
				return err
			}
			if !ok {
				if err := e.clearDeferredReview(ctx, tx, row); err != nil {
					return err
				}
				continue
			}
			view = s.issue
			if stored != nil {
				taskPR, err := e.scopePullRequestRow(ctx, tx, s)
				if err != nil {
					return err
				}
				if taskPR != nil {
					pr = *taskPR
				} else {
					pr = record.PullRequest{}
				}
			}
		}
		if !record.InWorkflow(view) || deferredReviewOf(row, &pr) == nil {
			if err := e.clearDeferredReview(ctx, tx, row); err != nil {
				return err
			}
			continue
		}
		if err := e.finishDeferredReview(ctx, tx, view, row, &pr, "the wait for a merge-state answer expired"); err != nil {
			return err
		}
	}
	return nil
}
