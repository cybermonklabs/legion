package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/escalation"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// heldEscalationFailure reads the held step's claim when it still records a failure from this run.
func heldEscalationFailure(ctx context.Context, tx pgx.Tx, records record.Store, ref record.StepRef) (string, error) {
	if ref.Starts() == 0 {
		return "", nil
	}
	run, found, err := records.Run(ctx, tx, ref)
	if err != nil || !found || run.Claim == "" {
		return "", err
	}
	claims, err := records.RoleClaims(ctx, tx, []claim.Token{run.Claim})
	if err != nil {
		return "", err
	}
	if held := claims[run.Claim]; held == nil || held.State != supervise.StateFailed {
		return "", nil
	}
	failed, err := store.ClaimTx(ctx, tx, run.Claim)
	if err != nil {
		return "", err
	}
	if failed.State != supervise.StateFailed || failed.FailedAt.Before(run.StartedAt) || failed.GivenEntry > run.Entry.Entry {
		return "", nil
	}
	return deathReason(intake.ClaimFailed{Reason: failed.Failure, Cause: failed.FailureCause,
		PodEnd: failed.PodEnd, Death: failed.LastDeathCause}, false), nil
}

func (e *Engine) escalateHold(ctx context.Context, tx pgx.Tx, s TaskScope, fact intake.RetryOrEscalate) (intake.Result, error) {
	hold := s.hold()
	var failure string
	if hold.Reason == "" {
		var err error
		failure, err = heldEscalationFailure(ctx, tx, e.store, s.run)
		if err != nil {
			return intake.Result{}, err
		}
	}
	now := e.now()
	routed, refusal, err := escalation.Route(ctx, tx, e.store, escalation.Request{Issue: &s.issue, By: fact.By, To: fact.To,
		Reason: fact.Reason, Task: heldSummary(s), Hold: hold, Failure: failure}, now)
	if err != nil || refusal != nil || !routed {
		return intake.Result{Refusal: refusal, Unspent: refusal != nil}, err
	}
	from := s.placedAt()
	if s.walk.State == record.TaskHeld {
		if err := e.holdTask(ctx, tx, &s, record.HoldEscalated); err != nil {
			return intake.Result{}, err
		}
	}
	if _, err := e.putScope(ctx, tx, &s); err != nil {
		return intake.Result{}, err
	}
	held, err := heldNoticeOf(ctx, e.store, tx, s)
	if err != nil {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, phaseHeldLine, "issue", s.issue.Key, "tree", s.issue.Tree, "from", held.Phase,
		"role", held.Role, "reason", held.Reason)
	// The legacy copies keep the reason their consumers use to recognize an escalated hold.
	notice := record.Notice{Kind: "held", Phase: from, Reason: string(record.HoldEscalated), Escalation: fact.Reason, Summary: heldSummary(s)}
	if err := e.notice(ctx, tx, s.issue.Key, notice); err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, escalation.QueueControllerCopy(ctx, tx, e.store, s.issue.Key, fact.To, record.ControllerNotice(notice), now)
}
