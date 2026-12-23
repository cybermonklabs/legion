package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// olderPluginTask applies one intake.OlderPluginTask: the boot found the claim's session on a
// plugin below the floor a phase worker's task needs (Config.TaskPluginFloor), up between turns
// and holding no task. Such a plugin does not ask the daemon for a task its agent missed, and the
// daemon sends no task again because an agent is silent, so the claim is queued, as a start row
// carrying the floor, the task the Legion plugin's ask would answer it: the session is restarted
// onto a plugin that asks before the task is sent, and the restart brings the task with it
// (supervise's gatePluginTask). It decides on the record read inside the fact's own transaction,
// by the rule the plugin's ask is answered by:
//
//   - the issue's own architect owing the owner step of an open acceptance (ownersOwedStep) is
//     queued a start carrying that step's text and its exact run (olderPluginOwnerStep);
//   - a phase worker that owes the step its plugin's ask would answer (owedPhaseWorkerStep) is
//     queued that phase's resume task (ResumeTask), built with the start builder (startRequest,
//     which carries the floor) and enqueued directly, as the ready's resume of a level worker is
//     (readyWorkerTask), with no start at, no slot mark and no hold for a merge forward. A worker
//     of an issue that gave its slot back to wait on another is queued as any other: its start
//     waits for no slot, as the plugin's answer holds none. A worker behind its entry is sent
//     that entry's own work by admission's owed-entry repair, whose start carries the floor too;
//   - every other claim is queued nothing.
//
// An engine built with no floor queues nothing.
func (e *Engine) olderPluginTask(ctx context.Context, tx pgx.Tx, fact intake.OlderPluginTask) (intake.Result, error) {
	if e.cfg.TaskPluginFloor <= 0 {
		return intake.Result{}, nil
	}
	if fact.Role == claim.RoleArchitect {
		return intake.Result{}, e.olderPluginOwnerStep(ctx, tx, fact)
	}
	read, err := e.owedPhaseWorkerStep(ctx, tx, fact.Issue, fact.Run, fact.Role, fact.Claim)
	if err != nil || read == nil {
		return intake.Result{}, err
	}
	resume, err := e.ResumeTask(ctx, tx, read.scope.of(fact.Role))
	if err != nil {
		return intake.Result{}, err
	}
	// The start re-asserts work the record already owes the worker, and its resume mark keeps the
	// outbox from sending a second prompt to a claim that holds its phase's task by the time the
	// row runs. It is built by the one builder of a phase worker's start (startRequest, which
	// carries the floor), naming the exact worker, and enqueued directly, as the ready's resume of
	// a level worker is (readyWorkerTask; StartOrOwe says why): it goes to a worker already at work
	// on the phase it is in, so it marks no movement of the issue and waits for no admission slot,
	// which an issue that gave its slot back to wait on another does not hold. Nor does it name a
	// start at (record.SuperviseRequest.StartAt): it is the task the plugin's ask would answer,
	// which carries no `legion working-copy` line, and the daemon decides nothing on a branch or a
	// head, so the row waits on no merged head and reads none from GitHub. Nor does the boot hold
	// the worker for a merge forward (holdSentWorker), which reads the ask's head against the pull
	// request's: the floored task goes only at the relaunch's ready, and that ready holds the worker
	// as every ready does (claimReady).
	worker, err := e.taskWorkerNamed(ctx, tx, read.scope, fact.Role)
	if err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, e.enqueue(ctx, tx, read.scope.issue.Key, startRequest(read.scope, fact.Role, worker, resume,
		read.entry.Entry.Entry, startMarks{resumeTask: true, resend: true}, e.cfg.TaskPluginFloor))
}

// olderPluginOwnerStep queues the issue's own architect, when it owes an owner step
// (ownersOwedStep) and holds no task, a start carrying that step's text with the floor: the task
// the Legion plugin's ask answers that architect. A held task no turn confirmed gets the floor at
// the daemon instead (supervise's RaisePluginFloor); a held task a turn confirmed gets nothing here
// or there, and is left to the relaunch of the stale-plugin lane, whose ready's catch-up tells the
// step. The start names the exact run of that acceptance
// (record.SuperviseRequest.OwnerStep), so the outbox finishes it unsent once that run no longer
// stands open, as it finishes an owner-step notice of that run, even where a later acceptance of
// the same generation has opened meanwhile.
func (e *Engine) olderPluginOwnerStep(ctx context.Context, tx pgx.Tx, fact intake.OlderPluginTask) error {
	owed, err := e.ownersOwedStep(ctx, tx, fact.Issue, fact.Claim)
	if err != nil || owed == nil || supervise.HoldsTask(owed.claim.Pending) {
		return err
	}
	run := owed.step.step.place.Notice(owed.step.run.Ref.Starts())
	return e.enqueue(ctx, tx, owed.issue.Key, record.SuperviseRequest{Op: "start", Tree: owed.issue.Tree, Role: claim.RoleArchitect,
		Generation: owed.issue.GenerationOf("start", claim.RoleArchitect), Phase: owed.step.step.at, Task: owed.step.task,
		MinPluginContract: e.cfg.TaskPluginFloor, OwnerStep: &run})
}
