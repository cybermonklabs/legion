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
	fact := intake.TakeInSettled{Operation: take.Operation, Architect: write.Architect}
	verdict := dispatch.VerdictOf(err)
	committed := verdict == dispatch.Committed
	permanent := verdict == dispatch.Refused || (err != nil && dispatch.NoRouteAtV2(err))
	if committed {
		answer.Issue, err = r.dispatch.IssueRow(ctx, take.Issue)
		permanent = takeInIssueMissing(err)
	}
	if err != nil {
		var refused *dispatch.Error
		if !permanent || !errors.As(err, &refused) {
			return err
		}
		code := refused.Code
		if code == "" {
			code = "HTTP_" + strconv.Itoa(refused.Status)
		}
		fact.Refusal = &intake.Refusal{Status: refused.Status, Code: code, Message: refused.Message}
	} else if committed && (answer.Issue.Key != take.Issue || intake.ParentKey(answer.Issue.Parent) != take.Parent) {
		fact.Refusal = &intake.Refusal{Status: http.StatusConflict, Code: "TAKE_IN_RECEIPT_MISMATCH",
			Message: fmt.Sprintf("Dispatch committed operation %s, but the issue read names %q under %q, not %s under %s",
				take.Operation, answer.Issue.Key, intake.ParentKey(answer.Issue.Parent), take.Issue, take.Parent)}
	} else if parent := intake.ParentKey(answer.Issue.Parent); !committed && (answer.Issue.Key != take.Issue || parent != take.Parent ||
		answer.TakenIn != (dispatch.TakeInReceipt{Operation: take.Operation, Session: take.Session, BlockID: take.BlockID, Tree: take.Tree})) {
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
			if takeInIssueMissing(err) {
				continue
			}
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

func takeInIssueMissing(err error) bool {
	var refusal *dispatch.Error
	return errors.As(err, &refusal) && refusal.Status == http.StatusNotFound && refusal.Code == dispatch.IssueNotFound
}
