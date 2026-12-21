package workflow

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// ObserveBacklog preserves the open work. Dispatch, not the local tree that owns the issue's
// running sessions, determines whether the issue or any ancestor is in backlog.
func (e *Engine) ObserveBacklog(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) (bool, error) {
	ancestor := issue.AncestorInBacklog
	if fact.AncestorInBacklog != nil {
		ancestor = *fact.AncestorInBacklog
	}
	wanted := fact.Status == "backlog" || ancestor
	if !wanted && issue.BacklogAt == nil && !issue.AncestorInBacklog {
		return false, nil
	}
	observed, err := e.observedIssue(ctx, tx, issue, fact)
	if err != nil {
		return true, err
	}
	if ancestor != issue.AncestorInBacklog {
		if _, err := tx.Exec(ctx, `update issues set ancestor_in_backlog = $2 where key = $1`, issue.Key, ancestor); err != nil {
			return true, err
		}
	}
	if issue.Phase == phase.Done && issue.BacklogAt == nil && !ancestor {
		return false, nil
	}
	if err := e.WriteIssue(ctx, tx, observed); err != nil {
		return true, err
	}
	if !wanted || issue.BacklogAt != nil {
		return true, nil
	}
	return true, e.stopForBacklog(ctx, tx, issue)
}

func (e *Engine) stopForBacklog(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	at := e.now().UTC().Truncate(time.Microsecond)
	if _, err := tx.Exec(ctx, `update issues set backlog_at = $2, backlog_stopped = false where key = $1`, issue.Key, at); err != nil {
		return err
	}
	if err := e.store.DropStatusWrites(ctx, tx, issue.Key); err != nil {
		return err
	}
	root, err := e.store.Issue(ctx, tx, issue.Tree)
	if err != nil {
		return err
	}
	treeGeneration := issue.TreeRun()
	if root != nil {
		treeGeneration = root.TreeRun()
	}
	return e.enqueue(ctx, tx, issue.Key, record.IssueSuspend{
		Tree: issue.Tree, Generation: issue.Generation, TreeGeneration: treeGeneration, BacklogAt: &at,
	})
}

// ReturnFromBacklog is reached only from admission, after the previous processes have ended.
func (e *Engine) ReturnFromBacklog(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	if _, err := tx.Exec(ctx, `update issues set backlog_at = null, backlog_stopped = false where key = $1`, issue.Key); err != nil {
		return err
	}
	if issue.DispatchStatus == "todo" && issue.Status != "todo" && !record.OutOfWorkflow(issue.Status) {
		if err := e.enqueue(ctx, tx, issue.Key, record.OrdinaryStatusWrite(issue.Status, "todo", "")); err != nil {
			return err
		}
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return err
	}
	claims, err := e.store.IssueClaims(ctx, tx, project, issue.Key)
	if err != nil {
		return err
	}
	for _, current := range claims {
		if current.Role != claim.RoleArchitect {
			continue // The open steps' owners come back through startQueuedOwners.
		}
		token, err := record.SuperviseClaimNamed(project, issue.Key, current.Role, current.Token)
		if err != nil {
			return err
		}
		if err := e.enqueue(ctx, tx, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: current.Role,
			Claim: token, Generation: issue.GenerationOf("start", current.Role)}); err != nil {
			return err
		}
	}
	owners, err := e.queuedPhaseOwners(ctx, tx)
	if err != nil {
		return err
	}
	wanted := owners.queued[:0]
	for _, owner := range owners.queued {
		if owner.scope.issue.Key == issue.Key {
			wanted = append(wanted, owner)
		}
	}
	owners.queued = wanted
	return e.startQueuedOwners(ctx, tx, owners, "backlog return")
}
