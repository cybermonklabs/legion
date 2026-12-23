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

// owedPhaseWorkerStep is the record of the step the claim token, the worker of role's step of
// issue key at run generation, owes now and would be answered the resume task of: the one rule the
// plugin's ask (PhaseWorkerTask) and the boot's step for an older plugin (olderPluginTask) both
// read. It reads the worker's record (phaseWorkerRecord) and holds the worker to
// unpromptedPhaseWorker's terms (a live claim of the step's worker, up and between turns, in no
// update round, holding no task it still works, with no acting stop and no queued start, on an
// issue at work in a tree that does not linger), the phase still owed (PhaseWorkerOwedTurn), no
// declared wait that still stands, and the claim level with the entry its step's run names
// (OwedEntry false: a claim behind it is sent that entry's own work by admission's owed-entry
// repair, and a resume there would have its completion refused as behind). An issue that gave its
// admission slot back to wait on another issue still owes its worker here: the plugin's answer
// writes no start row, holds no slot and starts no attempt. The boot's step writes a start, which
// waits for that slot, so it passes over such an issue itself (olderPluginTask). When a worker
// counts as silent is the plugin's to judge, so neither worker_silence_minutes nor the session's
// report is read. nil where the claim owes no such step.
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

// ownerOwing is the owner step an issue's own architect owes now (ownersOwedStep): the issue, the
// architect's claim as its role run reads it, and the step with the exact run of its acceptance.
type ownerOwing struct {
	issue record.Issue
	claim record.RoleClaim
	step  owedStep
}

// ownersOwedStep is the owner step the claim token owes now, by the one rule the plugin's ask
// (OwnersStepTask) and the boot's step for an older plugin (olderPluginOwnerStep) both read: token
// is issue key's own architect (record.OwnerClaim), up and between turns and in no update round,
// and the issue stands in an acceptance whose run started and has not ended, with no owner step of
// that run still queued (owedOwnersStep), whose text the workflow tells that step with
// (tellOwedStep). nil where the claim owes no such step.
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
