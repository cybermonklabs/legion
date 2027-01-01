package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/core"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// childArchitectStopped tells the workers that asked a stopped child architect who answers now. The architect above is
// told nothing: whoever asked for the stop knows of it, and it asks no act of that architect. The cleanup of a tree
// stops its workers too, so nobody is told there, also where the root came back to work while the cleanup runs.
func (e *Engine) childArchitectStopped(ctx context.Context, tx pgx.Tx, fact intake.ChildArchitectStopped) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil || claim.IsTreeRoot(issue.Key, issue.Tree) || !record.InWorkflow(*issue) {
		return intake.Result{}, err
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
		return intake.Result{}, err
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return intake.Result{}, err
	}
	if lifecycle, found, err := e.store.TreeLifecycle(ctx, tx, project, issue.Tree); err != nil || found && lifecycle.CleanupStarted {
		return intake.Result{}, err
	}
	_, err = e.tellTaskWorkersTheOwner(ctx, tx, *issue, "was stopped", []any{"issue", issue.Key, "tree", issue.Tree,
		"claim", fact.Claim, "generation", fact.Generation})
	return intake.Result{}, err
}

// tellTaskWorkersTheOwner tells each live worker with an open task for which the lost architect of child answered, on
// child and beneath it, who answers now. A worker that an earlier loss sent to this architect is so told again.
// It reports false where no such worker runs, and where the architect runs again or a start of it is queued. While a stop
// of the architect holds, a queued start does not count.
func (e *Engine) tellTaskWorkersTheOwner(ctx context.Context, tx pgx.Tx, child record.Issue, lost string, fields []any) (bool, error) {
	project, err := claim.ProjectToken(child.Project)
	if err != nil {
		return false, err
	}
	walk, err := record.ReadOwnerWalk(ctx, e.store, tx, project, child.Tree)
	if err != nil {
		return false, err
	}
	walk = walk.PastStops()
	if walk.Owner(child, false) == child.Key {
		return false, nil
	}
	asking, err := walk.AsksArchitectOf(child)
	if err != nil {
		return false, err
	}
	workers, err := record.LiveTaskWorkers(ctx, tx, asking)
	if err != nil || len(workers) == 0 {
		return false, err
	}
	owner, err := walk.Architect(child, true)
	if err != nil {
		return false, fmt.Errorf("the architect above %s: %w", child.Key, err)
	}
	told := make([]claim.Token, 0, len(workers))
	for _, worker := range workers {
		if err := e.enqueue(ctx, tx, worker.Issue, record.RoleMessage{Role: string(worker.Claim), Body: ownerLostMessage(child.Key, lost, owner)}); err != nil {
			return false, err
		}
		told = append(told, worker.Claim)
	}
	e.logOnCommit(ctx, "workflow: a child's own architect "+lost+"; the workers of the open tasks it answered for are told who answers now",
		append(fields, "workers", told, "owner", owner)...)
	return true, nil
}

func ownerLostMessage(child, lost string, owner claim.Token) string {
	return fmt.Sprintf("%s's own architect %s. Until it runs again, send what you would ask it to %s%s.", child, lost, core.RoleTopicPrefix, owner)
}
