package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func (r *outbox) takeIn(ctx context.Context, row record.OutboxRow, write record.TakeInWrite) error {
	var take *record.TakeIn
	var known map[string]bool
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		take, err = r.records.TakeIn(ctx, tx, write.Operation)
		if err != nil || take == nil || take.State != record.TakeInPending {
			return err
		}
		issues, err := r.records.IssuesOf(ctx, tx, r.dispatchProject, take.Issues)
		if err != nil {
			return err
		}
		known = make(map[string]bool, len(issues))
		for _, issue := range issues {
			known[issue.Key] = true
		}
		return nil
	}); err != nil || take == nil || take.State != record.TakeInPending {
		return err
	}
	answer, err := r.dispatch.TakeIn(ctx, row.Issue, dispatch.TakeInRequest{
		Parent: take.Parent, ExpectedParent: take.ExpectedParent, Tree: take.Tree, Session: take.Session,
		Operation: take.Operation, BlockID: take.BlockID, IncludeChildren: take.IncludeChildren,
	})
	fact := intake.TakeInSettled{Operation: take.Operation}
	if err != nil {
		var refused *dispatch.Error
		if !errors.As(err, &refused) || !permanentTakeInRefusal(refused) {
			return err
		}
		code := refused.Code
		if code == "" {
			code = "HTTP_" + strconv.Itoa(refused.Status)
		}
		fact.Refusal = &intake.Refusal{Status: refused.Status, Code: code, Message: refused.Message}
	} else if parent := intake.ParentKey(answer.Issue.Parent); answer.Issue.Key != take.Issue || parent != take.Parent ||
		answer.TakenIn != (dispatch.TakeInReceipt{Operation: take.Operation, Session: take.Session, BlockID: take.BlockID, Tree: take.Tree}) {
		fact.Refusal = &intake.Refusal{Status: http.StatusBadGateway, Code: "TAKE_IN_RECEIPT_MISMATCH",
			Message: fmt.Sprintf("Dispatch's receipt for issue %q (tree %q, parent %q, operation %q) does not match the reservation for %s in tree %s under %s (operation %s), or its architect or task block",
				answer.Issue.Key, answer.TakenIn.Tree, parent, answer.TakenIn.Operation, take.Issue, take.Tree, take.Parent, take.Operation)}
	} else {
		fact.Taken = true
		reading := intake.ObservedIssue(answer.Issue)
		if !known[take.Issue] {
			reading, err = r.prepareTakeIn(ctx, reading)
			if err != nil {
				return err
			}
		}
		fact.Readings = append(fact.Readings, reading)
		for _, key := range take.Issues {
			if key == take.Issue || known[key] {
				continue
			}
			child, err := r.dispatch.IssueRow(ctx, key)
			if err != nil {
				return err
			}
			reading, err := r.prepareTakeIn(ctx, intake.ObservedIssue(child))
			if err != nil {
				return err
			}
			fact.Readings = append(fact.Readings, reading)
		}
	}
	_, err = intake.ApplyFact(ctx, r.pool, "outbox", "take-in-settled:"+take.Operation, fact, r.handlers...)
	if err != nil {
		return err
	}
	if fact.Refusal != nil {
		r.log.Info("take-in settled as refused", "issue", row.Issue, "operation", take.Operation,
			"code", fact.Refusal.Code, "message", fact.Refusal.Message)
	}
	return nil
}

func permanentTakeInRefusal(refused *dispatch.Error) bool {
	switch refused.Status {
	case http.StatusUnauthorized, http.StatusRequestTimeout, http.StatusTooManyRequests:
		return false
	case http.StatusConflict:
		return refused.Code != dispatch.IdempotencyKeyInFlight
	default:
		return refused.Status >= http.StatusBadRequest && refused.Status < http.StatusInternalServerError
	}
}
