package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// tellClosedCheckFailed tells the controller of a fail recorded on issue, which this release
// closed on its checks (issues.closed_on_checks_at), in one closed-check-failed notice naming the
// issue, the check and the result (ClosedCheckFailedNotice). The close is the completion: Legion
// opens and reopens nothing for the issue, and the controller routes the fail as it routes any
// defect. An issue that an earlier release closed carries no mark and tells nobody. resultChanged
// read issue once before it chose this path, so the fact's normal read of an issue in verifying
// cannot race the completed issue's notice. A retraction, a pass, a pull request's move and a
// deploy carry no fail and tell nothing.
func (e *Engine) tellClosedCheckFailed(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchResultChanged) error {
	if fact.Verdict != "fail" || issue.ClosedOnChecksAt == nil {
		return nil
	}
	notice, err := record.ControllerNoticeOf(ClosedCheckFailedNotice(issue.Key, fact.Check, fact.ResultID))
	if err != nil {
		return err
	}
	if err := e.enqueue(ctx, tx, issue.Key, notice); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a fail after a close on checks is told to the controller", "issue", issue.Key, "tree", issue.Tree,
		"check", fact.Check, "result", fact.ResultID)
	return nil
}

// ClosedCheckFailedNotice is the closed-check-failed controller notice of a fail of check recorded
// as result on issue after it closed on its checks (texts.ClosedCheckFailedRecord).
func ClosedCheckFailedNotice(issue, check, result string) texts.ClosedCheckFailedRecord {
	return texts.ClosedCheckFailedRecord{NoticeHead: texts.NoticeHead{Kind: texts.ClosedCheckFailed, Issue: issue}, Check: check, Result: result}
}
