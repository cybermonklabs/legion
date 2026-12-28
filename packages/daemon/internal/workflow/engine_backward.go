package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	coreworkflow "github.com/cybermonklabs/legion/packages/daemon/internal/core/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
)

func (e *Engine) backward(ctx context.Context, tx pgx.Tx, fact intake.BackwardMove) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	if runs, ok := ctx.Value(factRunsKey{}).(*factRuns); ok {
		runs.requestBack(issue.Key, fact.Task)
	}
	return e.coreEvents.Request(ctx, tx, issue.Key, "", coreworkflow.NewBackward(0, coreworkflow.Backward{
		Task: fact.Task, Role: string(fact.Requester), To: coreworkflow.Phase(fact.To), ReturnTo: int64(fact.ReturnTo),
		Reason: fact.Reason, By: string(fact.By), Entry: fact.PhaseEntry, Generation: int64(fact.Generation),
		Run: coreworkflow.StepEntry{Task: fact.Entry.Place.Task, Kind: fact.Entry.Place.Kind, Place: int64(fact.Entry.Place.Place),
			Starts: fact.Entry.Starts}}))
}
