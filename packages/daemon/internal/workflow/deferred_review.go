package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// technicalReviewReadOwed is the rule both the completion and the read scheduler use, of s's task
// and reviewer, its reviewer's row: owed only for the reviewer's own row (never the report of
// another step of a join, as the tester's of tester+reviewer), where the task's reviewer's step
// runs where the task stands (TaskScope.reviewOpen: in reviewing, or at a join whose reviewer's
// step runs), the phase the task stands at being its standing (TaskScope.at).
func (e *Engine) technicalReviewReadOwed(s TaskScope, reviewer record.PhaseRow, pr *record.PullRequest) bool {
	issue, at := s.issue, s.at()
	if reviewer.Role != claim.RoleReviewer || e.cfg.ReadMergeState == nil || !s.reviewOpen() || !record.InWorkflow(issue) || !classify.ReviewedConflictingHead(&reviewer, pr) {
		return false
	}
	_, owed := record.OwedMergeForward(*pr, issue, nil, at)
	return !owed
}

// ConflictReviewer is the reviewer's own phases row for pr's task, as store holds it in tx, and
// false where that task's reviewer's step does not run where it stands (TaskScope.reviewOpen: in
// reviewing, or at a join whose reviewer's step runs) or the record holds no issue of pr. The task's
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
	if !s.reviewOpen() {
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

// finishDeferredReview consumes the wait in the transaction that sends its notice, on GitHub's
// answer for the head that decides it (mergeability): no time passing finishes it, and by the
// owner's decision the round's wait is the controller's to read from its hourly list
// (dispatch://INFRA-3570/ask/d5dc55fd-17f2-4dea-82fb-7a42afd35a1e). An open merge request takes
// the notice's place. A lingering tree leaves the notice pending. s is the scope of the task whose
// round the wait is of, the one pr's facts are read on (pullRequestScope), and the phase its
// reviewer's step stands at is that task's standing (TaskScope.at).
func (e *Engine) finishDeferredReview(ctx context.Context, tx pgx.Tx, s TaskScope, row record.PhaseRow, pr *record.PullRequest) error {
	issue, at := s.issue, s.at()
	if !record.InWorkflow(issue) {
		return nil
	}
	if _, owed := record.OwedMergeForward(*pr, issue, nil, at); owed {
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
	return e.tellStuckReview(ctx, tx, s, e.reviewRound(s.roundAt(), row, pulls), byMergeState)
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
