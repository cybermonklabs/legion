package workflow

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) tellClosedCheckFailed(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchResultChanged) error {
	if fact.Verdict != "fail" || issue.ClosedOnChecksAt == nil || fact.ResultID == "" {
		return nil
	}
	if err := EnqueueClosedCheckFailedAsk(ctx, tx, e.store, issue.Key, fact.Check, fact.ResultID, e.now()); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a failed check needs a person's decision after a close on checks", "issue", issue.Key, "tree", issue.Tree,
		"check", fact.Check, "result", fact.ResultID)
	return nil
}

func EnqueueClosedCheckFailedAsk(ctx context.Context, tx pgx.Tx, records record.Store, issue, check, result string, now time.Time) error {
	return record.EnqueuePersonAsk(ctx, records, tx, issue, record.PersonAsk{
		Question: fmt.Sprintf("Check %s recorded a fail (result %s) after %s closed on its checks. Legion reopens nothing. Is this a defect to fix?",
			askExcerpt(check, 120), askExcerpt(result, 120), issue),
		Options: []string{"Fix it in a new issue", "Not a defect"},
		Urgency: "med",
		Episode: "closed-check-failed:" + result,
	}, now)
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
