package workflow

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// KeepClosedCheckFailure retains a stored check failure for the verified root's next admission.
func (e *Engine) KeepClosedCheckFailure(ctx context.Context, tx pgx.Tx, fact intake.DispatchResultChanged) error {
	return e.keepClosedCheckFailure(ctx, tx, fact, nil, nil)
}

// KeepClosedChildCheckFailure retains the exact result of a verified close proved by Dispatch.
func (e *Engine) KeepClosedChildCheckFailure(ctx context.Context, tx pgx.Tx, fact intake.DispatchResultChanged, close *intake.TaskChildClose,
	offer func(record.Defect) error,
) error {
	if close == nil || fact.Retracted {
		return nil
	}
	return e.keepClosedCheckFailure(ctx, tx, fact, close, offer)
}

func (e *Engine) keepClosedCheckFailure(ctx context.Context, tx pgx.Tx, fact intake.DispatchResultChanged, close *intake.TaskChildClose,
	offer func(record.Defect) error,
) error {
	if fact.Retracted {
		return e.store.RetractCheckResultDefect(ctx, tx, fact.Key, fact.Check, fact.ResultID, fact.Commit, fact.RecordedAt)
	}
	if fact.Verdict != "fail" || fact.ResultID == "" || fact.Check == "" || fact.RecordedAt.IsZero() {
		return nil
	}
	issue, err := e.store.Issue(ctx, tx, fact.Key)
	if err != nil {
		return err
	}
	if close != nil {
		if issue == nil || !close.Matches(*issue, fact) {
			return fmt.Errorf("the local child %s changed before retaining its closed check result", fact.Key)
		}
	} else {
		if issue == nil || !claim.IsTreeRoot(issue.Key, issue.Tree) || issue.Status != record.DoneStatus ||
			issue.ClosedOnChecksAt == nil || fact.RecordedAt.Before(*issue.ClosedOnChecksAt) {
			return nil
		}
		if !issue.Behind(fact.Seq) && !intake.TaskFailureInClosedPeriod(ctx, fact, *issue.ClosedOnChecksAt) {
			return nil
		}
	}
	kept, err := e.store.Defects(ctx, tx, fact.Key)
	if err != nil || slices.ContainsFunc(kept, func(defect record.Defect) bool {
		return defect.Kind == record.DefectKindCheck && defect.Result == fact.ResultID
	}) {
		return err
	}
	defect := record.Defect{Issue: issue.Key, Generation: issue.Generation, Kind: record.DefectKindCheck,
		Text:  fmt.Sprintf("Dispatch recorded failure %s at commit %s.", fact.ResultID, fact.Commit),
		Check: fact.Check, Result: fact.ResultID, Head: fact.Commit, ReportedAt: fact.RecordedAt}
	defect.ID, err = e.store.PutDefect(ctx, tx, defect)
	if err != nil || offer == nil {
		return err
	}
	return offer(defect)
}

func (e *Engine) retainTaskChildReopen(ctx context.Context, tx pgx.Tx, issue record.Issue, reopen *intake.TaskChildReopen) ([]int64, error) {
	if !reopen.Matches(issue) {
		return nil, fmt.Errorf("the local child %s changed before applying its verified reopen", issue.Key)
	}
	for _, fact := range reopen.Retractions {
		if err := e.KeepClosedCheckFailure(ctx, tx, fact); err != nil {
			return nil, err
		}
	}
	for _, proof := range reopen.Failures {
		if err := e.KeepClosedChildCheckFailure(ctx, tx, proof.Result(), &proof, nil); err != nil {
			return nil, err
		}
	}
	if len(reopen.Failures) == 0 {
		return nil, nil
	}
	rows, err := e.store.OpenDefects(ctx, tx, issue.Key)
	if err != nil {
		return nil, err
	}
	var kept []int64
	for _, row := range rows {
		if row.Kind == record.DefectKindCheck && slices.ContainsFunc(reopen.Failures, func(proof intake.TaskChildClose) bool {
			fact := proof.Result()
			return row.Result == fact.ResultID && row.Check == fact.Check && row.Head == fact.Commit && row.ReportedAt.Equal(fact.RecordedAt)
		}) {
			kept = append(kept, row.ID)
		}
	}
	return kept, nil
}

func retainedClosedCheck(issue record.Issue, defect record.Defect) bool {
	return issue.ClosedOnChecksAt != nil && defect.Kind == record.DefectKindCheck && defect.Result != "" && defect.Open() &&
		!defect.ReportedAt.Before(*issue.ClosedOnChecksAt)
}

func (e *Engine) tellClosedCheckFailed(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchResultChanged) error {
	if fact.Verdict != "fail" || issue.ClosedOnChecksAt == nil {
		return nil
	}
	reason := fmt.Sprintf("%s closed on its checks, and check %s then recorded a fail: result %s. Legion opens and reopens nothing for it. "+
		"Route the fail as you route any defect.", issue.Key, fact.Check, fact.ResultID)
	if err := e.enqueue(ctx, tx, issue.Key, record.ControllerNotice{Kind: record.ClosedCheckFailedNotice, Reason: reason}); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a fail after a close on checks is told to the controller", "issue", issue.Key, "tree", issue.Tree,
		"check", fact.Check, "result", fact.ResultID)
	return nil
}
