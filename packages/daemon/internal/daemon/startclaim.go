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
	var reason string
	if (payload.Phase != "" || payload.RetroRun > 0) && held.SessionOfAnotherAgent(work.Agent) {
		reason = fmt.Sprintf("its claim's next work on %s is another agent's", issue.Key)
	} else if payload.PlanTask != "" && payload.Entry > 0 && payload.Entry != held.GivenEntryOf(payload.Role) {
		relaunch, err := r.needsBranchPreparationLaunch(ctx, issue, held, payload)
		if err != nil {
			return err
		}
		if relaunch {
			reason = fmt.Sprintf("its next step on %s enters or leaves branch preparation", issue.Key)
		}
	}
	if reason == "" {
		return nil
	}
	suspended, err := suspendClaim(ctx, machine, supervise.RequestSuspend{Claim: held.Token, By: supervise.SuspendedByDaemon, Reason: reason, StepSuspend: true})
	if err != nil {
		return err
	}
	if !suspended.RunsNothing() {
		return wait.Errorf("the %s's start on %s waits for its claim %s to end its turn", payload.Role, issue.Key, held.Token)
	}
	return nil
}

func (r *outbox) needsBranchPreparationLaunch(ctx context.Context, issue record.Issue, held supervise.Claim, payload record.SuperviseRequest) (relaunch bool, err error) {
	err = store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx) error {
		after, ok, err := r.records.RunOfEntry(ctx, tx, issue.Key, issue.Generation, held.Token, payload.Role, payload.Entry)
		if err != nil || !ok || after.Ref.Kind() != record.PlaceStep {
			return err
		}
		planned, err := r.records.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil || planned == nil {
			return err
		}
		if preparationOfRun(planned, after) != "" {
			relaunch = true
			return nil
		}
		if entry := held.GivenEntryOf(payload.Role); entry > 0 {
			before, ok, err := r.records.RunOfEntry(ctx, tx, issue.Key, issue.Generation, held.Token, payload.Role, entry)
			if err != nil {
				return err
			}
			if ok {
				relaunch = preparationOfRun(planned, before) != ""
			}
		}
		return nil
	})
	return relaunch, err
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

func entryHolds(taskEntry, roleEntry int64) bool {
	return taskEntry >= roleEntry
}
