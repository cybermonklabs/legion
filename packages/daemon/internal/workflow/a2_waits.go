package workflow

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) claimWaitDeclared(ctx context.Context, tx pgx.Tx, fact intake.WaitDeclared,
	refused func(code, text string) (intake.Result, error),
) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil {
		return intake.Result{}, err
	}
	if issue == nil || record.OutOfWorkflow(issue.Status) {
		return refused("WAIT_NOT_OPEN_PHASE", "the issue is no longer in the workflow")
	}
	session, _, err := e.store.ClaimSession(ctx, tx, fact.Claim)
	if err != nil {
		return intake.Result{}, err
	}
	if session == "" || session != fact.Session {
		return refused("WAIT_NOT_OPEN_PHASE", "the claim runs another session")
	}
	held, found, err := e.store.ClaimWaitOf(ctx, tx, fact.Claim)
	if err != nil {
		return intake.Result{}, err
	}
	if found && held.Wait.ID == fact.ID {
		return intake.Result{ClaimWait: &held}, nil
	}
	if found && held.Wait.EndedAt == nil {
		if _, err := e.store.EndClaimWait(ctx, tx, fact.Claim, held.Wait.ID, "replaced", "declaration:"+fact.ID, fact.At); err != nil {
			return intake.Result{}, err
		}
	}
	wait := record.ClaimWait{RunWait: record.RunWait{ID: fact.ID, WaitingOn: strings.TrimSpace(fact.WaitingOn), WakeAt: fact.WakeAt,
		DeclaredAt: fact.At, Session: fact.Session, TakenEntry: fact.TakenEntry, TakenDelivery: fact.TakenDelivery},
		EndsOn: fact.EndsOn, RunEpoch: issue.Engine.RunEpoch}
	if err := e.store.PutClaimWait(ctx, tx, fact.Claim, wait); err != nil {
		return intake.Result{}, err
	}
	stored, _, err := e.store.ClaimWaitOf(ctx, tx, fact.Claim)
	if err != nil {
		return intake.Result{}, err
	}
	due := wait.WakeAt
	if due.Before(fact.At) {
		due = fact.At
	}
	if err := e.enqueueAt(ctx, tx, issue.Key, record.WaitDue{ID: wait.ID, Claim: fact.Claim}, due); err != nil {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, "wait: declared on the claim", "issue", issue.Key, "claim", fact.Claim, "wait", wait.ID,
		"wake_at", wait.WakeAt, "ends_on", wait.EndsOn)
	news, err := e.store.EngineNewsOf(ctx, tx, issue.Key)
	if err != nil {
		return intake.Result{}, err
	}
	for _, eventType := range wait.EndsOn {
		mark, came := news[eventType]
		if !came || mark.RunEpoch != wait.RunEpoch || stored.TurnStart != nil && !mark.AppliedAt.After(*stored.TurnStart) {
			continue
		}
		if err := e.endClaimWaitAndWake(ctx, tx, *issue, stored, record.ClaimWaitNewsCause+eventType+" "+mark.ID,
			fmt.Sprintf("event:%d", mark.Seq), newsWakeText(eventType, mark.ID, issue.Key, wait.WaitingOn)); err != nil {
			return intake.Result{}, err
		}
		break
	}
	return intake.Result{ClaimWait: &stored}, nil
}

func newsWakeText(eventType, id, issue, waitingOn string) string {
	return fmt.Sprintf("Dispatch published %s %s on %s.\nYou waited on this: %s\nRead the work record with `dispatch work read --issue %s` and continue.",
		eventType, id, issue, waitingOn, issue)
}

func (e *Engine) claimWaitDue(ctx context.Context, tx pgx.Tx, fact intake.WaitDue) (intake.Result, error) {
	held, found, err := e.store.ClaimWaitOf(ctx, tx, fact.Claim)
	if err != nil || !found || held.Wait.ID != fact.ID || held.Wait.EndedAt != nil {
		return intake.Result{}, err
	}
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	if e.now().Before(held.Wait.WakeAt) {
		return intake.Result{}, fmt.Errorf("wait %s is not due until %s", fact.ID, held.Wait.WakeAt)
	}
	text := fmt.Sprintf("The time of your wait %s came.\nYou waited on this: %s\nContinue the work as it stands. If you must wait more, declare a new wait.",
		fact.ID, held.Wait.WaitingOn)
	return intake.Result{}, e.endClaimWaitAndWake(ctx, tx, *issue, held, record.ClaimWaitTimeCame, "wait-due:"+fact.ID, text)
}

func (e *Engine) engineNews(ctx context.Context, tx pgx.Tx, fact intake.EngineNews) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	if _, err := e.store.PutIssueEngine(ctx, tx, issue.Key, fact.Engine); err != nil {
		return intake.Result{}, err
	}
	if err := e.store.PutEngineNews(ctx, tx, issue.Key, fact.Type,
		record.EngineNewsMark{Seq: fact.Seq, ID: fact.ID, RunEpoch: fact.Engine.RunEpoch, AppliedAt: e.now()}); err != nil {
		return intake.Result{}, err
	}
	waits, err := e.store.OpenClaimWaits(ctx, tx, issue.Key)
	if err != nil {
		return intake.Result{}, err
	}
	for _, held := range waits {
		if !held.Wait.EndsOnEvent(fact.Type) || held.Wait.RunEpoch != fact.Engine.RunEpoch {
			continue
		}
		if err := e.endClaimWaitAndWake(ctx, tx, *issue, held, record.ClaimWaitNewsCause+fact.Type+" "+fact.ID, fmt.Sprintf("event:%d", fact.Seq),
			newsWakeText(fact.Type, fact.ID, issue.Key, held.Wait.WaitingOn)); err != nil {
			return intake.Result{}, err
		}
	}
	return intake.Result{}, nil
}

func (e *Engine) endClaimWaitAndWake(ctx context.Context, tx pgx.Tx, issue record.Issue, held record.HeldWait, cause, by, text string) error {
	ended, err := e.store.EndClaimWait(ctx, tx, held.Claim, held.Wait.ID, cause, by, e.now())
	if err != nil || !ended {
		return err
	}
	e.logOnCommit(ctx, "wait: ended on the claim", "issue", issue.Key, "claim", held.Claim, "wait", held.Wait.ID, "cause", cause, "ended_by", by)
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return err
	}
	named, err := record.SuperviseClaimNamed(project, issue.Key, held.Role, held.Claim)
	if err != nil {
		return err
	}
	start := record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: held.Role, Claim: named,
		Generation: issue.GenerationOf("start", held.Role), Task: text}
	if issue.A2() {
		start.WaitID = held.Wait.ID
	}
	return e.enqueue(ctx, tx, issue.Key, start)
}
