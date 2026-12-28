package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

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
