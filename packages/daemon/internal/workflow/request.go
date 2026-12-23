package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// requestRefusal judges fact, where it is an architect's request on one issue
// (intake.ArchitectRequest), on the record as the fact reads it, under the fact lock and before
// the fact's own handler reads anything: the one place every such fact passes (Apply). Its route
// judged the request on a read of the record taken before that lock, and an adoption, a new run,
// a re-parent or a new run of accepting can commit between the two. So the request stands only
// while its architect owns the issue now by the rule its route judged — an architect of the
// issue's tree (record.ArchitectOfTree, ISSUE_OUTSIDE_TREE otherwise), and for OwnerAbove the
// issue's own architect or one above it (record.ArchitectAbove, ISSUE_NOT_OWNED otherwise) — while
// the issue is on the generation its route read (the request's StaleGeneration otherwise; a
// generation of 0 is a plan given for an issue the route read unrecorded, which planGiven judges),
// and, for a request about the run of accepting (intake.EnteredRequest), while that run stands
// among the runs of its task at that generation (its StaleEntry otherwise): a run another task
// started since the route's read refuses nothing. A prospective tree's architect may
// register a plan at generation zero for a queued root that can join that tree (Adopting).
// Apply leaves each refusal unspent so a later request is judged on the then-current record.
// A request about an unrecorded issue is left to its handler.
func (e *Engine) requestRefusal(ctx context.Context, tx pgx.Tx, fact intake.Fact) (*intake.Refusal, error) {
	request, ok := fact.(intake.ArchitectRequest)
	if !ok {
		return nil, nil
	}
	call, ok := request.Request()
	if !ok {
		return nil, nil
	}
	issue, err := e.store.Issue(ctx, tx, call.Issue)
	if err != nil || issue == nil {
		return nil, err
	}
	owned, err := record.ArchitectOfTree(ctx, e.store, tx, call.By, *issue)
	if err == nil && !owned {
		owned, err = e.ownsPlanBeforeAdoption(ctx, tx, call, *issue)
	}
	if err != nil {
		return nil, err
	}
	if !owned {
		return intake.IssueOutsideTree(issue.Key, call.By, call.Operation), nil
	}
	if call.Owners == record.OwnerAbove {
		above, err := record.ArchitectAbove(ctx, e.store, tx, call.By, *issue)
		if err != nil {
			return nil, err
		}
		if !above {
			return intake.IssueNotOwned(call.Operation, issue.Key, call.By), nil
		}
	}
	if call.Generation != 0 && call.Generation != issue.Generation {
		return request.StaleGeneration(issue.Generation), nil
	}
	entered, ok := fact.(intake.EnteredRequest)
	if !ok {
		return nil, nil
	}
	read := entered.ReadEntry()
	now, err := e.store.OpenStep(ctx, tx, issue.Key, issue.Generation, read.Place.Task)
	if err != nil {
		return nil, err
	}
	if now != read {
		return entered.StaleEntry(now), nil
	}
	return nil, nil
}

// ownsPlanBeforeAdoption checks whether the giver is an architect of the prospective tree
// and the root's first step can use its generation-zero plan. The API read the Dispatch
// parent chain before this fact; the workflow reads only the recorded issues.
func (e *Engine) ownsPlanBeforeAdoption(ctx context.Context, tx pgx.Tx, call intake.Request, issue record.Issue) (bool, error) {
	if call.Generation != 0 || call.Adopting == "" || issue.Tree == call.Adopting {
		return false, nil
	}
	architect, err := record.ArchitectOfTree(ctx, e.store, tx, call.By, record.Issue{Key: issue.Key, Tree: call.Adopting, Project: issue.Project})
	if err != nil || !architect {
		return false, err
	}
	return e.planAwaitsAdoption(ctx, tx, issue, call.Adopting)
}
