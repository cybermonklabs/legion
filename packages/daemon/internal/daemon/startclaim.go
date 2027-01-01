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

func (r *outbox) prepareClaimForStep(ctx context.Context, machine *supervise.Machine, row record.OutboxRow, issue record.Issue,
	payload record.SuperviseRequest, work supervise.StartWork, seen runsSeen) (finished bool, err error) {
	held := machine.Claim()
	if !((payload.Phase != "" || payload.RetroRun > 0) && held.SessionOfAnotherAgent(work.Agent)) {
		return false, nil
	}
	if held.RunsNothing() && row.ID >= held.LastStartRow {
		return false, nil
	}
	custody, err := r.claimHoldsTask(ctx, held)
	if err != nil {
		return false, err
	}
	fence := int64(0)
	if custody {
		fence = row.ID
	}
	if supersededStart(fence, held) {
		return true, r.startSuperseded(ctx, row, issue, payload, work, held)
	}
	if held.RunsNothing() {
		return false, nil
	}
	reason := fmt.Sprintf("its claim's next work on %s is another agent's", issue.Key)
	ended, err := endClaim(ctx, machine, supervise.RequestEnd{Claim: held.Token, Reason: reason, StartRow: fence}.Seen(issue.Key, seen.of(held.Token)))
	if err != nil {
		return false, err
	}
	if supersededStart(fence, ended) {
		return true, r.startSuperseded(ctx, row, issue, payload, work, ended)
	}
	if !ended.RunsNothing() {
		return false, wait.Errorf("the %s's start on %s waits for its claim %s to end its turn", payload.Role, issue.Key, held.Token)
	}
	return false, nil
}

func supersededStart(fence int64, c supervise.Claim) bool {
	return fence > 0 && fence < c.LastStartRow
}

func (r *outbox) claimHoldsTask(ctx context.Context, c supervise.Claim) (bool, error) {
	if c.Pending != nil && c.Pending.TaskLaunch != nil {
		return true, nil
	}
	if r.supervisor.store == nil {
		return false, nil
	}
	return r.supervisor.store.HasTaskClaim(ctx, c.Token)
}

func (r *outbox) startSuperseded(ctx context.Context, row record.OutboxRow, issue record.Issue, payload record.SuperviseRequest,
	work supervise.StartWork, c supervise.Claim) error {
	r.log.Info("outbox start of another agent's work, queued before the start its claim stands at, reaches a claim that holds its task; finished without acting",
		"row", row.ID, "start-row", c.LastStartRow, "issue", issue.Key, "claim", c.Token, "state", c.State,
		"agent", work.Agent, "sessionAgent", c.SessionAgent)
	return r.owedRowDropped(ctx, issue.Key, payload)
}

// endClaim sends request and answers the claim it left. An end refused because the claim is in its turn, or because
// the claim began a later run after the end was decided (supervise.ErrEndOutdated), leaves the claim running, which
// the caller reads in the answer.
func endClaim(ctx context.Context, machine *supervise.Machine, request supervise.RequestEnd) (supervise.Claim, error) {
	err := machine.Handle(ctx, request)
	var refused *supervise.RefusedError
	if err != nil && !errors.Is(err, supervise.ErrInTurn) && !errors.Is(err, supervise.ErrEndOutdated) && !errors.As(err, &refused) {
		return supervise.Claim{}, fmt.Errorf("end the session of claim %s (%s): %w", request.Claim, request.Reason, err)
	}
	// The published claim, read after the end without the machine's lock, so a start that takes the machine next does
	// not hold this answer until it ends.
	return machine.View().Claim, nil
}

func afterCloseStart(payload record.SuperviseRequest) bool {
	return payload.RetroRun > 0 || payload.RetroWake
}

func resumeOrWake(payload record.SuperviseRequest) bool {
	return payload.RuleResume || payload.WakeKind != ""
}

func (r *outbox) startOnAnotherAgentsSession(ctx context.Context, row record.OutboxRow, issue record.Issue,
	payload record.SuperviseRequest, machine *supervise.Machine, found bool) (finished bool, err error) {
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

func entryHolds(taskEntry, roleEntry int64) bool {
	return taskEntry >= roleEntry
}
