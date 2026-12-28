package record

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

type RetainedReviewResult string

const (
	RetainedReviewEqual      RetainedReviewResult = "equal"
	RetainedReviewChanged    RetainedReviewResult = "changed"
	RetainedReviewUnreadable RetainedReviewResult = "unreadable"
)

const RetainedInputBaseWait = "retained-input-base"

type RetainedReviewTarget struct {
	ComparisonID string `json:"comparisonId"`
	InputHead    string `json:"inputHead"`
	BaseRef      string `json:"baseRef"`
}

type RetainedReviewReceipt struct {
	RetainedReviewTarget
	BaseHead string               `json:"baseHead,omitempty"`
	Result   RetainedReviewResult `json:"result"`
}

func RetainedReviewOf(issue Issue, p *StoredPlan, run Run) (RetainedReviewTarget, bool) {
	if run.PullRequest != nil {
		return RetainedReviewTarget{}, false
	}
	return RetainedReviewAttemptOf(issue, p, run)
}

// RetainedReviewAttemptOf identifies the open attempt even after its pull request binds.
func RetainedReviewAttemptOf(issue Issue, p *StoredPlan, run Run) (RetainedReviewTarget, bool) {
	if p == nil || !p.TaskAttestations || !p.PreparationBarred(run.Ref.Task().String(), run.Ref.Place().TaskPlace()) {
		return RetainedReviewTarget{}, false
	}
	task, found := p.TaskOf(run.Ref.Task().String())
	if !found {
		return RetainedReviewTarget{}, false
	}
	return task.retainedReviewAttemptOf(issue, run)
}

func (t PlanTask) RetainedReviewOf(issue Issue, run Run) (RetainedReviewTarget, bool) {
	if run.PullRequest != nil {
		return RetainedReviewTarget{}, false
	}
	return t.retainedReviewAttemptOf(issue, run)
}

func (t PlanTask) retainedReviewAttemptOf(issue Issue, run Run) (RetainedReviewTarget, bool) {
	if len(t.Needs) != 1 || t.State != TaskRunning || t.JoinAttempt == 0 || run.Ref.Generation() != issue.Generation ||
		run.Ref.Place() != t.Place.StepPlace(t.Task) || run.Ref.Kind() != PlaceStep || run.Ref.Position() <= 1 ||
		run.Mark != RunOpen || run.Role != claim.RoleReviewer || run.Entry.GivenPull.Number != 0 ||
		issue.DefaultBranch == "" {
		return RetainedReviewTarget{}, false
	}
	head := t.JoinedInputs[t.Needs[0]]
	if !commitid.Valid(head) {
		return RetainedReviewTarget{}, false
	}
	id := fmt.Sprintf("%s/%d/%s/%d/%d/%d/%d", issue.Key, issue.Generation, t.Task, t.Place.Position, run.Ref.Starts(), run.Entry.Entry, t.JoinAttempt)
	return RetainedReviewTarget{ComparisonID: id, InputHead: head, BaseRef: issue.DefaultBranch}, true
}

func (r RetainedReviewTarget) ResultOf(receipt *RetainedReviewReceipt) RetainedReviewResult {
	if receipt == nil || receipt.RetainedReviewTarget != r {
		return ""
	}
	return receipt.Result
}

func (s *Postgres) RetainedReview(ctx context.Context, tx pgx.Tx, ref StepRef) (*RetainedReviewReceipt, error) {
	var receipt *RetainedReviewReceipt
	err := tx.QueryRow(ctx, `select retained_input_review from step_starts
		where issue = $1 and generation = $2 and task = $3 and kind = $4 and place = $5 and starts = $6`,
		ref.Issue(), int64(ref.Generation()), ref.Task().String(), ref.Kind(), ref.Position(), ref.Starts()).Scan(&receipt)
	if err != nil {
		return nil, fmt.Errorf("read the retained input review of %s: %w", ref.describe(), err)
	}
	return receipt, nil
}

func (s *Postgres) KeepRetainedReview(ctx context.Context, tx pgx.Tx, run Run, receipt RetainedReviewReceipt) error {
	ref := run.Ref
	tag, err := tx.Exec(ctx, `update step_starts set retained_input_review = $8::jsonb
		where issue = $1 and generation = $2 and task = $3 and kind = $4 and place = $5 and starts = $6 and entry = $7 and run = 'open'`,
		ref.Issue(), int64(ref.Generation()), ref.Task().String(), ref.Kind(), ref.Position(), ref.Starts(), run.Entry.Entry, receipt)
	if err != nil {
		return fmt.Errorf("keep the retained input review of %s: %w", ref.describe(), err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("keep the retained input review of %s: %w", ref.describe(), errNoRun)
	}
	return nil
}
