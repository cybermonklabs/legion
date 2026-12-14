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
	_, owed := record.OwedMergeForward(*pr, issue, nil, at)
	return !owed
}

// ConflictReviewer is the reviewer's own phases row for pr's task, as store holds it in tx, and
// false where that task stands outside reviewing or the record holds no issue of pr. The task's
// scope (pullRequestScopeIn) selects the task whose branch pr is on, else the task that merges.
// taskReviewer reads the role's row where that task stands, as mergeability weighs the conflict
// it confirms. Every planned step, including one of a plan of one task, reads its own row; a run
// with no plan rows reads the role's row now.
func ConflictReviewer(ctx context.Context, store record.Store, tx pgx.Tx, pr record.PullRequest) (record.PhaseRow, bool, error) {
	issue, err := store.Issue(ctx, tx, pr.Issue)
	if err != nil || issue == nil {
		return record.PhaseRow{}, false, err
	}
	stored, err := store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return record.PhaseRow{}, false, err
	}
	s, err := pullRequestScopeIn(*issue, stored, pr)
	if err != nil {
		return record.PhaseRow{}, false, err
	}
	if s.at() != phase.Reviewing {
		return record.PhaseRow{}, false, nil
	}
	rows, err := store.Phases(ctx, tx, issue.Key)
	if err != nil {
		return record.PhaseRow{}, false, err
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
// merge request takes the notice's place. A tree that left the workflow (record.TreeLeft) leaves
// the notice pending. s is the scope of the task whose round the wait is of, the one pr's facts
// are read on (pullRequestScope), and the phase its reviewer's step stands at is that task's
// standing (TaskScope.at).
func (e *Engine) finishDeferredReview(ctx context.Context, tx pgx.Tx, s TaskScope, row record.PhaseRow, pr *record.PullRequest, by string) error {
	issue, at := s.issue, s.at()
	if !record.InWorkflow(issue) {
		return nil
	}
	if _, owed := record.OwedMergeForward(*pr, issue, nil, at); owed {
		return e.clearDeferredReview(ctx, tx, row)
	}
	if treeLeft, err := record.TreeLeft(ctx, e.store, tx, issue.Tree); err != nil || treeLeft {
		return err
	}
	if err := e.clearDeferredReview(ctx, tx, row); err != nil {
		return err
	}
	pulls, err := e.roundPullsAt(ctx, tx, s, pr)
	if err != nil {
		return err
	}
	return e.tellStuckReview(ctx, tx, s, e.reviewRound(at, row, pulls), by)
}

// tellStuckReview tells the architect about this task's stuck review round. Its topic names the
// reviewer claim of this task's stored run, not a reviewer working another task.
func (e *Engine) tellStuckReview(ctx context.Context, tx pgx.Tx, s TaskScope, r round, by string) error {
	issue := s.issue
	var reviewer claim.Token
	if recordsSteps(issue) {
		var err error
		reviewer, err = e.taskWorkerOf(ctx, tx, s, claim.RoleReviewer)
		if err != nil {
			return err
		}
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
	plans := make(map[string]*record.StoredPlan)
	for _, row := range due {
		issue := byKey[row.Issue]
		if issue == nil || !record.InWorkflow(*issue) {
			if err := e.clearDeferredReview(ctx, tx, row); err != nil {
				return err
			}
			continue
		}
		stored, seen := plans[row.Issue]
		if !seen {
			if stored, err = e.store.Plan(ctx, tx, issue.Key, issue.Generation); err != nil {
				return err
			}
			plans[row.Issue] = stored
		}
		var s TaskScope
		var found bool
		if row.StepTask == "" {
			s, err = standingScopeOn(*issue, stored)
			if err != nil {
				return err
			}
			found = true
		} else {
			s, found = scopeOrNoPlan(*issue, stored, row.StepTask)
		}
		if found && s.at() == phase.Held && s.placedAt() == phase.Reviewing {
			// The release of the hold puts the task back at its review, where the wait still
			// stands for the round it held.
			continue
		}
		if !found || s.at() != phase.Reviewing {
			if err := e.clearDeferredReview(ctx, tx, row); err != nil {
				return err
			}
			continue
		}
		// The wait names the pull request whose merge state it waits for, the task's own or one
		// the issue links (record.DeferredReviewStuck's Repo and Number).
		var pr *record.PullRequest
		if row.Decision != nil && row.Decision.DeferredStuck != nil {
			waiting := row.Decision.DeferredStuck
			if pr, err = e.store.PullRequestRowByNumber(ctx, tx, waiting.Repo, waiting.Number); err != nil {
				return err
			}
			if pr != nil && pr.Issue != issue.Key {
				pr = nil
			}
		}
		if deferredReviewOf(row, pr) == nil {
			if err := e.clearDeferredReview(ctx, tx, row); err != nil {
				return err
			}
			continue
		}
		if err := e.finishDeferredReview(ctx, tx, s, row, pr, "the wait for a merge-state answer expired"); err != nil {
			return err
		}
	}
	return nil
}
