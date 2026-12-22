package admit

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// A merged root continues under the same tree run; only a rerun clears its tree's work.
func (a *Admission) readmitRequest(ctx context.Context, tx pgx.Tx, stored record.Issue, o observed, request workflow.Request) error {
	route, err := a.engine.RouteRequest(ctx, tx, stored, request)
	if err != nil {
		return fmt.Errorf("route the request on %s: %w", stored.Key, err)
	}
	switch route {
	case workflow.RequestStartsChange:
		return a.continueChange(ctx, tx, stored, o, request)
	case workflow.RequestWaits:
		o.Status = "todo"
		return a.recordObservation(ctx, tx, stored, o)
	}
	return a.readmit(ctx, tx, stored, o)
}

// A continuation keeps the tree's run and design gate. Its promotion resumes the architect if
// needed and returns the members without clearing their work.
func (a *Admission) continueChange(ctx context.Context, tx pgx.Tx, stored record.Issue, o observed, request workflow.Request) error {
	oldGeneration := stored.Generation
	if stored.TreeReopenedEpoch != 0 {
		if err := a.store.MarkTreeReopened(ctx, tx, stored.Key, 0); err != nil {
			return err
		}
	}
	stored.Project, stored.Title, stored.HandedOver = a.project, o.Title, true
	stored.Parent = record.ParentOf(o.Parent)
	stored.Rank, stored.Priority, stored.Resolved = o.Rank, o.Priority, o.Resolved
	stored.Status, stored.DispatchStatus = "todo", "todo"
	stored.LastDispatchSeq = o.Seq
	stored.Ancestry = nil
	if err := a.engine.WriteIssue(ctx, tx, stored); err != nil {
		return fmt.Errorf("record the request on %s: %w", stored.Key, err)
	}
	if err := a.store.OweMembers(ctx, tx, stored.Key); err != nil {
		return fmt.Errorf("record the request on %s: %w", stored.Key, err)
	}
	if err := a.endTreeGeneration(ctx, tx, stored.Tree, oldGeneration); err != nil {
		return err
	}
	started, err := a.engine.StartRequestedChange(ctx, tx, stored.Key, request, workflow.ChangePlace{Tree: stored.Key, Parent: stored.Parent})
	if err != nil {
		return fmt.Errorf("start the next change of %s: %w", stored.Key, err)
	}
	if started == nil {
		return nil
	}
	pg.OnCommit(ctx, func() {
		a.log.Info("admission: a request on a merged issue starts its next change", "issue", started.Key, "tree", started.Tree,
			"generation", started.Generation)
	})
	return nil
}

// endTreeGeneration ends generation, the run of tree that its own root's todo leaves: the tree's
// slots are freed under a pause (releaseTreeSlots). readmit and continueChange both call it for a
// root.
func (a *Admission) endTreeGeneration(ctx context.Context, tx pgx.Tx, tree string, generation uint64) error {
	if err := a.releaseTreeSlots(ctx, tx, tree); err != nil {
		return fmt.Errorf("end generation %d of %s: %w", generation, tree, err)
	}
	return nil
}

// Keep the asker on a merged child's request while its tree is stopped. A request that needs
// merge evidence keeps its asker on the pending read instead.
func (a *Admission) strandedRequest(ctx context.Context, tx pgx.Tx, stored record.Issue, status string, request workflow.Request) error {
	if status != "todo" || stored.Status == "todo" || claim.IsTreeRoot(stored.Key, stored.Tree) {
		return nil
	}
	if stored.Phase != phase.Done && stored.Phase != phase.Verifying {
		return nil
	}
	place, _, err := a.engine.ChildRequestPlace(ctx, tx, stored)
	if err != nil || place == coreworkflow.ChildRequestInTree {
		return err
	}
	route, err := a.engine.RouteRequest(ctx, tx, stored, request)
	if err != nil || route != workflow.RequestStartsChange {
		return err
	}
	return a.engine.KeepRequest(ctx, tx, stored, request)
}

// A child's merge answer is handled by the workflow; admission places the continuing root.
func (a *Admission) applyMergeRead(ctx context.Context, tx pgx.Tx, fact intake.MergeRead) error {
	stored, request, standing, err := a.engine.MergeReadRequest(ctx, tx, fact)
	if err != nil || !standing {
		return err
	}
	if !claim.IsTreeRoot(stored.Key, stored.Tree) || !stored.Readmittable() {
		return nil
	}
	if err := a.store.CancelMergeRead(ctx, tx, stored.Key); err != nil {
		return err
	}
	o := observed{Title: stored.Title, Parent: deref(stored.Parent), Rank: stored.Rank, Priority: stored.Priority, Resolved: stored.Resolved,
		Status: "todo", Shown: stored.DispatchStatus, Ancestry: stored.Ancestry, HandedOver: stored.HandedOver, Seq: stored.LastDispatchSeq}
	return a.continueChange(ctx, tx, stored, o, request)
}
