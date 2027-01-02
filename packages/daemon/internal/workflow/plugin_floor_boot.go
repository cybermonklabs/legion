package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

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
	// A worker that finished its entry owes no work: an older plugin alone moves no process.
	if held := read.run.Claim; held.CompletedPhase.Matches(held.Session, read.scope.issue.GenerationOf("start", fact.Role),
		read.scope.workPhase(), read.scope.pullRequestTask(), read.entry.Entry.Entry, held.WorkRevision) {
		return intake.Result{}, nil
	}
	resume, err := e.ResumeTask(ctx, tx, read.scope.of(fact.Role))
	if err != nil {
		return intake.Result{}, err
	}
	worker, err := e.taskWorkerNamed(ctx, tx, read.scope, fact.Role)
	if err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, e.enqueue(ctx, tx, read.scope.issue.Key, startRequest(read.scope, fact.Role, worker, resume,
		read.entry.Entry.Entry, startMarks{resumeTask: true, resend: true}, e.cfg.TaskPluginFloor))
}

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
