package workflowcore

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func (c Core) loadAssignedReview(ctx context.Context, tx pgx.Tx, issue record.Issue, r workflow.Report) (*workflow.AssignedReview, error) {
	assignment, err := c.store.ReviewAssignmentOf(ctx, tx, issue.Key)
	if err != nil || assignment == nil || assignment.Delivered == nil {
		return nil, err
	}
	stored, err := record.CurrentDeliveredReview(ctx, c.store, tx, issue, *assignment)
	if err != nil || stored == nil {
		return nil, err
	}
	var token string
	err = tx.QueryRow(ctx, `select token from claims where token = $1 for share`, r.Claim).Scan(&token)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	actor, err := store.ClaimTx(ctx, tx, claim.Token(token))
	if err != nil {
		return nil, err
	}
	if actor.Tree != issue.Tree || !assignment.ServedBy(actor, actor.Session) {
		return nil, nil
	}
	delivery := assignment.Delivered
	review := &workflow.AssignedReview{
		Entry: delivery.Entry, Generation: int64(assignment.Generation), TreeGeneration: int64(assignment.TreeGeneration),
		Task: delivery.PullTask, Head: assignment.Head, Claim: string(actor.Token), Agent: string(delivery.Agent), Session: actor.Session,
		Targets: make(map[string]workflow.AssignedReviewTarget, len(delivery.Targets)),
	}
	byIssue, err := c.store.SubmittedReviewsOf(ctx, tx, []string{issue.Key})
	if err != nil {
		return nil, err
	}
	if receipt := record.AssignedReviewReceipt(byIssue[issue.Key], *assignment, actor.Session); receipt != nil {
		review.Receipt = workflow.AssignedReviewReceipt{ID: receipt.ReviewID, Event: workflow.AssignedReviewEvent(receipt.Event),
			Entry: receipt.Entry, Head: receipt.Head, Session: receipt.Session}
	}
	for task, target := range delivery.Targets {
		authors, known := stored.ImplementationAuthors(task)
		review.Targets[task] = workflow.AssignedReviewTarget{Head: target.Head, Authors: authors, AuthorsKnown: known}
	}
	err = tx.QueryRow(ctx, `select exists (select 1 from assigned_review_reports where entry = $1)`, delivery.Entry).Scan(&review.AlreadyRecorded)
	return review, err
}

func (c Core) completeAssignedReview(ctx context.Context, tx pgx.Tx, subject string, f workflow.Effect) error {
	report := f.AssignedReview
	if report == nil {
		return fmt.Errorf("complete assigned review of %s: the effect names no report", subject)
	}
	assignment, err := c.store.ReviewAssignmentOf(ctx, tx, subject)
	if err != nil {
		return err
	}
	if assignment == nil || assignment.Delivered == nil || assignment.Delivered.Entry != report.Entry ||
		int64(assignment.Generation) != report.Generation || int64(assignment.TreeGeneration) != report.TreeGeneration ||
		assignment.Head != report.Head || assignment.Delivered.Reported {
		return record.ErrReviewAssignmentStale
	}
	kept, err := record.RecordAssignedReview(ctx, tx, *assignment, report.Session, report.ReviewID, report.Record, report.Verdict)
	if err != nil {
		return err
	}
	if !kept {
		return fmt.Errorf("complete assigned review of %s: entry %d acquired another report while locked", subject, report.Entry)
	}
	return record.FinishAssignedReview(ctx, tx, *assignment)
}
