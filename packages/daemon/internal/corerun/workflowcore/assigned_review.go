package workflowcore

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func (c completion) assignedReview(ctx context.Context, tx pgx.Tx, f intake.HandoffComplete) (string, *intake.Refusal, error) {
	stale := &intake.Refusal{Status: 409, Code: "REVIEW_ASSIGNMENT_STALE",
		Message: "The claim does not serve the current assigned review at the delivered head and joined inputs."}
	records := record.NewStore()
	assignment, err := records.ReviewAssignmentOf(ctx, tx, f.Issue)
	if err != nil {
		return "", nil, err
	}
	if assignment == nil || assignment.Delivered == nil || f.Role != claim.RoleReviewer ||
		f.Entry != assignment.Delivered.Entry || f.Generation != assignment.Generation || f.Commit != assignment.Head ||
		f.Task != assignment.Delivered.PullTask || f.Session == "" {
		return "", stale, nil
	}
	issue, err := records.Issue(ctx, tx, f.Issue)
	if err != nil {
		return "", nil, err
	}
	if issue == nil {
		return "", stale, nil
	}
	stored, err := record.CurrentDeliveredReview(ctx, records, tx, *issue, *assignment)
	if err != nil {
		return "", nil, err
	}
	if stored == nil {
		return "", stale, nil
	}
	var token string
	err = tx.QueryRow(ctx, `select token from claims where token = $1 for share`, string(f.Claim)).Scan(&token)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", stale, nil
	}
	if err != nil {
		return "", nil, err
	}
	actor, err := store.ClaimTx(ctx, tx, f.Claim)
	if err != nil {
		return "", nil, err
	}
	if actor.Tree != issue.Tree || !assignment.ServedBy(actor, f.Session) {
		return "", stale, nil
	}
	byIssue, err := records.SubmittedReviewsOf(ctx, tx, []string{f.Issue})
	if err != nil {
		return "", nil, err
	}
	receipt := record.AssignedReviewReceipt(byIssue[f.Issue], *assignment, f.Session)
	if receipt == nil {
		return "", &intake.Refusal{Status: 409, Code: "ASSIGNED_REVIEW_RECEIPT_REQUIRED",
			Message: "Submit a review at the assigned head from this claim's current session before completing the handoff."}, nil
	}
	verdict := workflow.VerdictPass
	if receipt.Event == record.ReviewRequestChanges {
		verdict = workflow.VerdictFail
	}
	if verdict == workflow.VerdictPass {
		independent := false
		for id := range assignment.Delivered.Targets {
			independent = independent || record.IndependentAssignedReview(stored, *assignment.Delivered, id)
		}
		if !independent {
			return "", &intake.Refusal{Status: 409, Code: "ASSIGNED_REVIEW_NOT_INDEPENDENT",
				Message: "The assigned reviewer supplies no independent pass for the delivered implementation. The pass is still owed."}, nil
		}
	}
	if c.judge {
		return verdict, nil, nil
	}
	if f.HandoffRecord == "" || f.HandoffVersion < 1 {
		return "", &intake.Refusal{Status: 409, Code: "HANDOFF_REPORT_REQUIRED", Message: "The assigned review needs its saved handoff report."}, nil
	}
	kept, err := record.RecordAssignedReview(ctx, tx, *assignment, f.Session, receipt.ReviewID, f.HandoffRecord, verdict)
	if err != nil {
		return "", nil, err
	}
	if !kept {
		return "", &intake.Refusal{Status: 409, Code: AlreadyRecordedCode, Message: "This assigned review report was already recorded."}, nil
	}
	return verdict, nil, record.FinishAssignedReview(ctx, tx, *assignment)
}
