package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A takeover can change authority without changing the generation or the open entry the route read.
func (e *Engine) requestRefusal(ctx context.Context, tx pgx.Tx, fact intake.Fact) (*intake.Refusal, error) {
	request, ok := fact.(intake.ArchitectRequest)
	if !ok {
		return nil, nil
	}
	call, ok := request.Request()
	if !ok {
		return nil, nil
	}
	if refusal, err := intake.ArchitectSessionRefusal(ctx, e.store, tx, call.By); err != nil || refusal != nil {
		return refusal, err
	}
	issue, err := e.store.Issue(ctx, tx, call.Issue)
	if err != nil || issue == nil {
		return nil, err
	}
	owned, err := record.ArchitectOfTree(ctx, e.store, tx, call.By, *issue)
	if err == nil && !owned {
		owned, err = e.ownsByItsRelease(ctx, tx, call, *issue)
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
	if claim.IsTreeRoot(issue.Key, issue.Tree) && (call.Operation == "close_root" || call.Operation == "register_gate") {
		root, err := record.ArchitectOfManagingRoot(ctx, e.store, tx, call.By, *issue)
		if err != nil {
			return nil, err
		}
		if !root {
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

func (e *Engine) ownsByItsRelease(ctx context.Context, tx pgx.Tx, call intake.Request, issue record.Issue) (bool, error) {
	if call.Generation != 0 || call.Adopting == "" || issue.Tree == call.Adopting {
		return false, nil
	}
	managers, err := e.store.IssueManagers(ctx, tx, []string{issue.Key})
	if err != nil || managers[issue.Key].Tree != "" {
		return false, err
	}
	architect, err := record.ArchitectOfTree(ctx, e.store, tx, call.By, record.Issue{Key: issue.Key, Tree: call.Adopting, Project: issue.Project})
	if err != nil || !architect {
		return false, err
	}
	return e.releasedToFirstStep(ctx, tx, issue, call.Adopting)
}
