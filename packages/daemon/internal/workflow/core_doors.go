package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The doors below are the engine's writes the workflow core's adapter (internal/corerun/workflowcore)
// carries the core's effects through. They take and answer record types alone, since the adapter
// reaches the engine through an interface of its own and imports no internal/workflow: the engine's
// own tests build that adapter over their engine.

// StartStep starts role's step of task on issue, the step the task stands at as the record holds it
// once its move is written, as a move's start does (start): the task its worker is told is composed
// from where the work stands and the report of the step that ended, handoff, the row that report
// completed (startReport); the entry is raised and the run opened (enter), and the start is queued
// (started). from is the phase the move left and movedBack whether it went back.
func (e *Engine) StartStep(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, role claim.Role, handoff record.PhaseRow,
	from phase.Phase, movedBack bool,
) error {
	s, err := e.scopeOf(ctx, tx, issue, task)
	if err != nil {
		return err
	}
	return e.start(ctx, tx, s, role, record.WaitedStart{StartReport: startReport(issue, handoff), StepWaitFrom: from, StartMovedBack: movedBack}, taskPull{})
}

// SendOwedEntryOfStep is SendOwedEntry on the scope of step of issue (ScopeOfStep).
func (e *Engine) SendOwedEntryOfStep(ctx context.Context, tx pgx.Tx, issue record.Issue, step record.RunningStep, run record.Run) error {
	s, err := e.ScopeOfStep(ctx, tx, issue, step)
	if err != nil {
		return err
	}
	return e.SendOwedEntry(ctx, tx, s, step.Role, run)
}

// JudgeClose is the judge of issue's close (judgeClose), which the merger's completion in verifying
// asks again once the record no longer owes it (mergerCompleted).
func (e *Engine) JudgeClose(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	return e.judgeClose(ctx, tx, issue)
}
