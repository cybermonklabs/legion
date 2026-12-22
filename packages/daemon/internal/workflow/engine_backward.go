package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

// backward is a move back (request_backward_move), which the workflow core judges and applies (its
// backward event): refused, changing nothing, or the move's task returned to the
// place it names, with the move's notice, the run it left ended failed and returned there, the
// reason posted on the issue, and the open defects of the task carried out of its retro or its merge
// first. A member's report may ask the join to return; a direct move would leave its siblings
// without their reports. The core also fences the task's current worker, the architect's
// generation and acceptance run, and work already on main.
// The route checks the reason's bounds, and requestRefusal fences the architect's ownership.
func (e *Engine) backward(ctx context.Context, tx pgx.Tx, fact intake.BackwardMove) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	return e.coreEvents.Request(ctx, tx, issue.Key, "", coreworkflow.NewBackward(0, coreworkflow.Backward{
		Task: fact.Task, Role: string(fact.Requester), To: coreworkflow.Phase(fact.To), ReturnTo: int64(fact.ReturnTo),
		Reason: fact.Reason, By: string(fact.By), Entry: fact.PhaseEntry, Generation: int64(fact.Generation),
		Run: coreworkflow.StepEntry{Task: fact.Entry.Place.Task, Kind: fact.Entry.Place.Kind, Place: int64(fact.Entry.Place.Place),
			Starts: fact.Entry.Starts}}))
}
