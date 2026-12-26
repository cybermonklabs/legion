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
	ended, err := endClaim(ctx, machine, supervise.RequestEnd{Claim: held.Token, Reason: reason})
	if err != nil {
		return err
	}
	if !ended.RunsNothing() {
		return wait.Errorf("the %s's start on %s waits for its claim %s to end its turn", payload.Role, issue.Key, held.Token)
	}
	return nil
}

func endClaim(ctx context.Context, machine *supervise.Machine, request supervise.RequestEnd) (supervise.Claim, error) {
	err := machine.Handle(ctx, request)
	var refused *supervise.RefusedError
	if err != nil && !errors.Is(err, supervise.ErrInTurn) && !errors.As(err, &refused) {
		return supervise.Claim{}, fmt.Errorf("end the session of claim %s (%s): %w", request.Claim, request.Reason, err)
	}
	return machine.Claim(), nil
}

func afterCloseStart(payload record.SuperviseRequest) bool {
	return payload.RetroRun > 0 || payload.RetroWake
}

func resumeOrWake(payload record.SuperviseRequest) bool {
	return payload.RuleResume || payload.WakeKind != ""
}

func (r *outbox) startOnAnotherAgentsSession(ctx context.Context, row record.OutboxRow, issue record.Issue,
	payload record.SuperviseRequest, machine *supervise.Machine, found bool, waitRun record.Run) (finished bool, err error) {
	if !found || payload.Agent != "" {
		return false, nil
	}
	held := machine.Claim()
	if held.State != supervise.StateQueued || held.SessionAgent == "" {
		return false, nil
	}
	var stepRole claim.Role
	var stepAgent stepplan.AgentID
	var standsInStep bool
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		if payload.WaitID != "" && waitRun.Ref.Kind() == record.PlaceStep {
			stepRole = waitRun.Role
			var err error
			stepAgent, err = record.WaitRunAgent(ctx, tx, r.records, waitRun.Ref)
			standsInStep = stepAgent != ""
			return err
		}
		var err error
		stepRole, stepAgent, standsInStep, err = workflow.StandingStepAgent(ctx, r.records, tx, issue)
		return err
	}); err != nil {
		return false, err
	}
	if !standsInStep || stepRole != payload.Role || !held.SessionOfAnotherAgent(stepAgent) {
		return false, nil
	}
	if resumeOrWake(payload) {
		r.log.Info("outbox resume or wake names no agent and would run the session of another agent than its step's; finished without acting",
			"row", row.ID, "issue", issue.Key, "role", payload.Role, "wake", payload.WakeKind, "stepAgent", stepAgent)
		return true, nil
	}
	r.log.Info("outbox start names no agent and must act on a claim whose session is another agent's than the step the issue stands at; waiting for its step's agent start",
		"row", row.ID, "issue", issue.Key, "role", payload.Role, "stepAgent", stepAgent)
	return false, wait.Routine(wait.Errorf("the %s start on %s waits for the start of its step's agent", payload.Role, issue.Key))
}

func workflowStart(payload record.SuperviseRequest) bool {
	return !checkerStart(payload) && !afterCloseStart(payload)
}

func checkerStart(payload record.SuperviseRequest) bool {
	return payload.CheckLook > 0 || checkWaitStart(payload)
}

func checkWaitStart(payload record.SuperviseRequest) bool {
	return payload.CheckLook == 0 && !payload.CheckOpenedAt.IsZero() && payload.WakeKind != ""
}

func (r *outbox) launchQueuedStart(ctx context.Context, machine *supervise.Machine, key string, q record.SuperviseRequest, event supervise.Event) error {
	if !workflowStart(q) || q.AfterSignOff {
		return machine.Handle(ctx, event)
	}
	c := machine.Claim()
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := r.records.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if issue == nil {
			return supervise.ErrStartLeft
		}
		eligible, err := record.CheckQueuedStart(ctx, tx, r.records, *issue, c.Token, q, c.State)
		if err != nil {
			return err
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
