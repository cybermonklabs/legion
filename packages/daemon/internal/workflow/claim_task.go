package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// PhaseWorkerTask is the task the session of token's claim, the worker of role's step of issue
// key at run generation, is answered when its plugin asks, between the worker's turns, what task
// the worker should start (api's POST /legion/v1/claims/task, api.ClaimTaskReader): the resume task
// of the step it owes (owedPhaseWorkerStep), with no start row, no delivery, no run and no notice.
// The daemon sends no task on its own because an agent is silent, so this answer is how a worker
// that missed its task gets it again. Every other claim is answered "". head is the commit the
// resume task names (resumeTaskNaming), "" where it names none.
//
// The answer is the step's resume task alone, with no `legion working-copy` start line on any
// change: the daemon keys nothing on a branch and decides nothing about where a task starts or on
// which base, which are the agent's choices.
func (e *Engine) PhaseWorkerTask(ctx context.Context, tx pgx.Tx, key string, generation uint64, role claim.Role, token claim.Token) (task, head string, err error) {
	read, err := e.owedPhaseWorkerStep(ctx, tx, key, generation, role, token)
	if err != nil || read == nil {
		return "", "", err
	}
	return e.resumeTaskNamingFrom(ctx, tx, read.scope.of(role), nil)
}

func (e *Engine) owedPhaseWorkerStep(ctx context.Context, tx pgx.Tx, key string, generation uint64, role claim.Role, token claim.Token) (*phaseWorkerReading, error) {
	read, err := e.phaseWorkerRecord(ctx, tx, key, generation, role, token)
	if err != nil || read == nil || read.waits {
		return nil, err
	}
	issue := read.scope.issue
	if !unpromptedPhaseWorker(issue, read.root, read.gate, role, read.scope.workPhase(), read.run) {
		return nil, nil
	}
	if OwedEntry(read.run, read.root, role, read.entry.Entry.Entry) {
		return nil, nil
	}
	return read, nil
}

// OwnersStepTask is the task the session of token's claim is answered when its plugin asks,
// between its turns, what task it should start (api's POST /legion/v1/claims/task,
// api.ClaimTaskReader), where token is the claim of issue key's own architect: the text of the
// owner step it owes (ownersOwedStep). The daemon tells no step again because an owner is silent.
// Every other claim is answered "". head is the commit that text names (resumeTaskNaming), ""
// where it names none.
func (e *Engine) OwnersStepTask(ctx context.Context, tx pgx.Tx, key string, token claim.Token) (task, head string, err error) {
	owed, err := e.ownersOwedStep(ctx, tx, key, token)
	if err != nil || owed == nil {
		return "", "", err
	}
	return owed.step.task, owed.step.head, nil
}

type ownerOwing struct {
	issue record.Issue
	claim record.RoleClaim
	step  owedStep
}

func (e *Engine) ownersOwedStep(ctx context.Context, tx pgx.Tx, key string, token claim.Token) (*ownerOwing, error) {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return nil, err
	}
	owner, err := record.OwnerClaim(*issue)
	if err != nil || owner != token {
		return nil, nil
	}
	run, err := e.store.RoleRun(ctx, tx, owner, *issue, claim.RoleArchitect)
	if err != nil {
		return nil, err
	}
	c := run.Claim
	if c == nil || (c.State != supervise.StateReady && c.State != supervise.StateIdle) || c.UpdateRound != "" {
		return nil, nil
	}
	owed, ok, err := e.owedOwnersStep(ctx, tx, *issue)
	if err != nil || !ok {
		return nil, err
	}
	return &ownerOwing{issue: *issue, claim: *c, step: owed}, nil
}
