package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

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
