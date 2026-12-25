package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func (r *outbox) prepareClaimForStep(ctx context.Context, machine *supervise.Machine, issue record.Issue,
	payload record.SuperviseRequest, work supervise.StartWork) error {
	held := machine.Claim()
	if held.RunsNothing() {
		return nil
	}
	if !((payload.Phase != "" || payload.RetroRun > 0) && held.SessionOfAnotherAgent(work.Agent)) {
		return nil
	}
	reason := fmt.Sprintf("its claim's next work on %s is another agent's", issue.Key)
	suspended, err := suspendClaim(ctx, machine, supervise.RequestSuspend{Claim: held.Token, By: supervise.SuspendedByDaemon, Reason: reason, StepSuspend: true})
	if err != nil {
		return err
	}
	if !suspended.RunsNothing() {
		return wait.Errorf("the %s's start on %s waits for its claim %s to end its turn", payload.Role, issue.Key, held.Token)
	}
	return nil
}

func suspendClaim(ctx context.Context, machine *supervise.Machine, request supervise.RequestSuspend) (supervise.Claim, error) {
	err := machine.Handle(ctx, request)
	var refused *supervise.RefusedError
	if err != nil && !errors.Is(err, supervise.ErrSuspendHeld) && !errors.As(err, &refused) {
		return supervise.Claim{}, fmt.Errorf("suspend claim %s (%s): %w", request.Claim, request.Reason, err)
	}
	return machine.Claim(), nil
}

func afterCloseStart(payload record.SuperviseRequest) bool {
	return payload.RetroRun > 0 || payload.RetroWake
}

func resumeOrWake(payload record.SuperviseRequest) bool {
	return payload.RuleResume || payload.ReleaseResume || payload.WakeKind != ""
}

func (r *outbox) startOnStepSuspension(ctx context.Context, row record.OutboxRow, issue record.Issue,
	payload record.SuperviseRequest, machine *supervise.Machine, found bool) (finished bool, err error) {
	if !found || payload.Agent != "" {
		return false, nil
	}
	held := machine.Claim()
	if !held.StepSuspends() {
		return false, nil
	}
	if resumeOrWake(payload) {
		r.log.Info("outbox resume or wake names no agent and would run a claim the daemon suspended for a step of another agent; finished without acting",
			"row", row.ID, "issue", issue.Key, "role", payload.Role, "wake", payload.WakeKind)
		return true, nil
	}
	var stepRole claim.Role
	var stepAgent stepplan.AgentID
	var standsInStep bool
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		stepRole, stepAgent, standsInStep, err = workflow.StandingStepAgent(ctx, r.records, tx, issue)
		return err
	}); err != nil {
		return false, err
	}
	if standsInStep && stepRole == payload.Role && held.SessionOfAnotherAgent(stepAgent) {
		r.log.Info("outbox start names no agent and must act on a claim the daemon suspended for the step the issue stands at; waiting for its step's agent start",
			"row", row.ID, "issue", issue.Key, "role", payload.Role, "stepAgent", stepAgent)
		return false, wait.Routine(wait.Errorf("the %s start on %s waits for the claim's step suspension to resolve for the step's agent", payload.Role, issue.Key))
	}
	r.log.Info("outbox start names no agent on a claim whose step suspension the issue has moved past; acting on it",
		"row", row.ID, "issue", issue.Key, "role", payload.Role)
	return false, nil
}

func workflowStart(payload record.SuperviseRequest) bool {
	return payload.CheckLook == 0 && !checkWaitStart(payload) && !afterCloseStart(payload)
}

func checkWaitStart(payload record.SuperviseRequest) bool {
	return payload.CheckLook == 0 && !payload.CheckOpenedAt.IsZero() && (payload.WakeKind != "" || payload.ReleaseResume)
}

func (r *outbox) launchQueuedStart(ctx context.Context, machine *supervise.Machine, key string, q record.SuperviseRequest, event supervise.Event) error {
	if !workflowStart(q) || q.AfterSignOff {
		return machine.Handle(ctx, event)
	}
	c := machine.Claim()
	if c.ProjectReleased() {
		return machine.Handle(ctx, event)
	}
	actor := record.StartClaimState{State: c.State, SuspendedBy: c.SuspendedBy, Holder: c.Holder()}
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := r.records.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if issue == nil {
			return supervise.ErrStartLeft
		}
		eligible, err := record.CheckQueuedStart(ctx, tx, r.records, *issue, c.Token, q, actor)
		if err != nil {
			return err
		}
		if eligible.Held {
			return fmt.Errorf("start %s of %s: %w", q.Role, key, c.RuleHoldError())
		}
		if eligible.Refusal != "" {
			return fmt.Errorf("%s: %w", eligible.Refusal, supervise.ErrStartLeft)
		}
		return nil
	}); err != nil {
		return err
	}
	return machine.Handle(ctx, event)
}
