package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) declareArchitectWait(ctx context.Context, tx pgx.Tx, key string, token claim.Token, wait record.RunWait) (*record.ArchitectWait, error) {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil || !record.InWorkflow(*issue) {
		return nil, err
	}
	owner := record.ArchitectWait{Issue: key, Generation: issue.Generation, Claim: token, RunWait: wait}
	if put, err := e.store.PutArchitectWait(ctx, tx, owner); err != nil || !put {
		return nil, err
	}
	if err := e.queueWaitTime(ctx, tx, key, wait); err != nil {
		return nil, err
	}
	e.logOnCommit(ctx, "wait: declared", "issue", key, "claim", token, "wait", wait.ID, "wake_at", wait.WakeAt)
	return &owner, nil
}

func (e *Engine) architectWaitNews(ctx context.Context, tx pgx.Tx, fact intake.WaitNews) (intake.Result, error) {
	wait, found, err := e.store.ArchitectWaitOfClaim(ctx, tx, fact.Claim)
	if err != nil || !found || wait.Issue != fact.Issue || wait.ID != fact.ID || wait.Session != fact.Session {
		return intake.Result{}, err
	}
	ended, err := e.store.EndArchitectWait(ctx, tx, wait, "news reached the session", "news:"+fact.ID, e.now())
	return intake.Result{WaitEnded: ended}, err
}

func (e *Engine) architectWaitDue(ctx context.Context, tx pgx.Tx, fact intake.WaitDue) error {
	wait, found, err := e.store.ArchitectWaitOfID(ctx, tx, fact.Issue, fact.ID)
	if err != nil || !found || wait.EndedAt != nil {
		return err
	}
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil {
		return err
	}
	by, now := "wait-due:"+fact.ID, e.now()
	if issue == nil || !wait.Applies(*issue) {
		_, err := e.store.EndArchitectWait(ctx, tx, wait, "the architect's work or session changed", by, now)
		return err
	}
	if now.Before(wait.WakeAt) {
		return fmt.Errorf("wait %s is not due until %s", fact.ID, wait.WakeAt)
	}
	ended, err := e.store.EndArchitectWait(ctx, tx, wait, "its time came", by, now)
	if err != nil || !ended {
		return err
	}
	return e.wakeDeclaredWait(ctx, tx, issue, wait.Claim, claim.RoleArchitect, wait.RunWait, nil)
}

// ArchitectWaitTimeCurrent is the common expiry fence before a wake can start a claim or reach a
// live session. Before start the caller has no live session, so Applies uses the stored one alone.
func ArchitectWaitTimeCurrent(ctx context.Context, records record.Store, tx pgx.Tx, issue string, token claim.Token, session, id string) (bool, error) {
	wait, found, err := records.ArchitectWaitOfClaim(ctx, tx, token)
	if err != nil || !found || wait.Issue != issue || wait.ID != id || wait.EndCause != "its time came" ||
		(session != "" && wait.Session != session) {
		return false, err
	}
	current, err := records.Issue(ctx, tx, issue)
	return current != nil && wait.Applies(*current), err
}
