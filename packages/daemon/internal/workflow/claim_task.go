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
// of that step (ResumeTask), the text the daemon's silence repair sends such a worker
// (repairSilence), with no start row, no delivery, no run and no notice. It reads the record the
// repair decides on (phaseWorkerRecord) and holds the worker to the repair's own rule, all but its
// moment: unpromptedPhaseWorker's terms (a live claim of the step's worker, up and between turns,
// in no update round, holding no task it still works, with no acting stop and no queued start, on
// an issue at work in a tree that does not linger), the phase still owed (PhaseWorkerOwedTurn), no
// declared wait that still stands, and the claim level with the entry its step's run names
// (OwedEntry false: a claim behind it is sent that entry's own work by admission's owed-entry
// repair, and a resume answered there would have its completion refused as behind). An answer
// writes no start row, so it needs no admission slot: an issue that gave its slot back because a
// worker of another step declared a wait (ReleasedForWaitAt) still answers this worker its task,
// and the asker's own standing wait is D2's, answered nothing before this is read
// (api's claimTask). The moment of a silence is the plugin's to judge, so neither the
// silence bound nor the session's report is read. Every other claim is answered "". head is the
// commit the resume task names (resumeTaskNaming), "" where it names none.
//
// The answer is the step's resume task alone, with no `legion working-copy` start line on any
// change: the daemon keys nothing on a branch and decides nothing about where a task starts or on
// which base, which are the agent's choices.
func (e *Engine) PhaseWorkerTask(ctx context.Context, tx pgx.Tx, key string, generation uint64, role claim.Role, token claim.Token) (task, head string, err error) {
	read, err := e.phaseWorkerRecord(ctx, tx, key, generation, role, token)
	if err != nil || read == nil || read.waits {
		return "", "", err
	}
	issue := read.scope.issue
	if !unpromptedPhaseWorker(issue, read.root, read.gate, role, read.scope.workPhase(), read.run) {
		return "", "", nil
	}
	if OwedEntry(read.run, read.root, role, read.entry.Entry.Entry) {
		return "", "", nil
	}
	return e.resumeTaskNamingFrom(ctx, tx, read.scope.of(role), nil)
}

// OwnersStepTask is the task the session of token's claim is answered when its plugin asks,
// between its turns, what task it should start (api's POST /legion/v1/claims/task,
// api.ClaimTaskReader), where token is the claim of issue key's own architect
// (record.OwnerClaim): the text of the owner step of the acceptance the issue stands in whose run
// started and has not ended, with no owner step of that run still queued (owedOwnersStep), which
// is what the periodic pass over a silent owner tells it again (ownerSilent, tellOwedStep). The
// claim is held to that pass's rule, all but its moment: up and between turns and in no update
// round. Every other claim is answered "". head is the commit that text names
// (resumeTaskNaming), "" where it names none.
func (e *Engine) OwnersStepTask(ctx context.Context, tx pgx.Tx, key string, token claim.Token) (task, head string, err error) {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return "", "", err
	}
	owner, err := record.OwnerClaim(*issue)
	if err != nil || owner != token {
		return "", "", nil
	}
	run, err := e.store.RoleRun(ctx, tx, owner, *issue, claim.RoleArchitect)
	if err != nil {
		return "", "", err
	}
	if c := run.Claim; c == nil || (c.State != supervise.StateReady && c.State != supervise.StateIdle) || c.UpdateRound != "" {
		return "", "", nil
	}
	owed, ok, err := e.owedOwnersStep(ctx, tx, *issue)
	if err != nil || !ok {
		return "", "", err
	}
	return owed.task, owed.head, nil
}
