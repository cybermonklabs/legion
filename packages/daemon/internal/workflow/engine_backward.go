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
// first. The core refuses a move of work whose own merge takes or that is on main, one no earlier place
// serves, one by a role that does not run the step or by a claim that does not work it, one behind the
// entry its phase stands on, one in a lingering tree, and the architect's of another generation or
// run of accepting than its route read. The architect's ownership of the issue was judged before,
// on the record as the fact reads it (requestRefusal), and the reason's bounds by the route (api's
// phaseBackward). An issue the record does not hold changes nothing. The core's apply runs on ctx
// marked with the issue it moves (backwardRequest), so the move's return out of the merge, which
// ends no retro beside it (the core's applyBackward), is told from the core's other returns out of
// the merge, which end it (RecordPass).
func (e *Engine) backward(ctx context.Context, tx pgx.Tx, fact intake.BackwardMove) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	ctx = context.WithValue(ctx, backwardRequest{}, issue.Key)
	return e.coreEvents.Request(ctx, tx, issue.Key, "", coreworkflow.NewBackward(0, coreworkflow.Backward{
		Task: fact.Task, Role: string(fact.Requester), To: coreworkflow.Phase(fact.To), ReturnTo: int64(fact.ReturnTo),
		Reason: fact.Reason, By: string(fact.By), Entry: fact.PhaseEntry, Generation: int64(fact.Generation),
		Run: coreworkflow.StepEntry{Task: fact.Entry.Place.Task, Kind: fact.Entry.Place.Kind, Place: int64(fact.Entry.Place.Place),
			Starts: fact.Entry.Starts}}))
}

// backwardRequest is the key of the issue whose move back (request_backward_move) the workflow
// core applies on a context (backward).
type backwardRequest struct{}

// movedBackByRequest says whether ctx is the workflow core's apply of a move back
// (request_backward_move) of issue (backward).
func movedBackByRequest(ctx context.Context, issue string) bool {
	moved, _ := ctx.Value(backwardRequest{}).(string)
	return moved != "" && moved == issue
}
