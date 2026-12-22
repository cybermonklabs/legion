package workflow

import (
	"context"
	"fmt"
	"strings"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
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
	if fact.ResultID != "" {
		ask := record.PersonAsk{
			Question: fmt.Sprintf("Check %s recorded a fail (result %s) after %s closed on its checks. Legion reopens nothing. Is this a defect to fix?",
				askExcerpt(fact.Check, 120), askExcerpt(fact.ResultID, 120), issue.Key),
			Options: []string{"Fix it in a new issue", "Not a defect"},
			Urgency: "med",
			Episode: "closed-check-failed:" + fact.ResultID,
		}
		if err := record.EnqueuePersonAsk(ctx, e.store, tx, issue.Key, ask, e.now()); err != nil {
			return err
		}
	}
	e.logOnCommit(ctx, "workflow: a fail after a close on checks is told to the controller", "issue", issue.Key, "tree", issue.Tree,
		"check", fact.Check, "result", fact.ResultID)
	return nil
}

// Cap each excerpt so variable text cannot consume the Dispatch question limit or hide the action.
func askExcerpt(text string, limit int) string {
	end := runeOffset(text, limit)
	excerpt := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return ' '
		}
		return r
	}, text[:end])
	if end < len(text) {
		excerpt += "…"
	}
	return excerpt
}
