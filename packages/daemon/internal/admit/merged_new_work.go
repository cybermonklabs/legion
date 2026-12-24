package admit

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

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
	return a.readmit(ctx, tx, stored, o, false)
}

func (a *Admission) readmitHanded(ctx context.Context, tx pgx.Tx, stored record.Issue, o observed, request workflow.Request) error {
	if stored.Phase == phase.Done {
		return a.readmitRequest(ctx, tx, stored, o, request)
	}
	return a.readmit(ctx, tx, stored, o, stored.CarriesRun())
}

func (a *Admission) readmitOrphan(ctx context.Context, tx pgx.Tx, stored record.Issue, o observed, request workflow.Request) error {
	if stored.Phase == phase.Verifying {
		return a.readmitRequest(ctx, tx, stored, o, request)
	}
	return a.readmitHanded(ctx, tx, stored, o, request)
}

func requestOn(stored record.Issue, observation intake.DispatchIssue) workflow.Request {
	request := workflow.RequestOf(observation)
	request.Recorded = stored.Status == "todo"
	return request
}

func (a *Admission) continueChange(ctx context.Context, tx pgx.Tx, stored record.Issue, o observed, request workflow.Request) error {
	if waits, err := a.engine.ChangeWaitsForRuns(ctx, tx, stored); err != nil || waits {
		if err != nil {
			return err
		}
		return a.enqueue(ctx, tx, stored.Key, record.OrdinaryStatusWrite(stored.DispatchStatus, o.Status, workflow.ChangeWaitsForRunsWords(stored.Key)),
			a.now())
	}
	oldTree, oldGeneration := stored.Tree, stored.Generation
	orphan := !claim.IsTreeRoot(stored.Key, oldTree)
	var gates map[record.DesignStep]record.DesignGate
	if orphan {
		var err error
		if gates, err = a.leaveTree(ctx, tx, &stored, true); err != nil {
			return err
		}
		stored.TakenBack = false
	}
	stored.Project, stored.Title, stored.HandedOver = a.project, o.Title, true
	stored.Parent = record.ParentOf(o.Parent)
	stored.Rank, stored.Priority, stored.Resolved = o.Rank, o.Priority, o.Resolved
	stored.Status, stored.DispatchStatus = "todo", "todo"
	stored.LingerUntil = nil
	stored.LastDispatchSeq = o.Seq
	stored.Ancestry = nil
	if err := a.engine.WriteIssue(ctx, tx, stored); err != nil {
		return fmt.Errorf("record the request on %s: %w", stored.Key, err)
	}
	if err := a.store.OweMembers(ctx, tx, stored.Key); err != nil {
		return fmt.Errorf("record the request on %s: %w", stored.Key, err)
	}
	if orphan {
		if err := a.carryLeftTree(ctx, tx, stored.Key, oldTree); err != nil {
			return err
		}
	} else if err := a.endTreeGeneration(ctx, tx, oldTree, oldGeneration); err != nil {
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
			"generation", started.Generation, "from_tree", oldTree)
	})
	if orphan {
		return a.carryGateTo(ctx, tx, *started, gates)
	}
	return nil
}

func (a *Admission) leaveTree(ctx context.Context, tx pgx.Tx, stored *record.Issue, carryGate bool) (map[record.DesignStep]record.DesignGate, error) {
	if err := a.engine.StopLeftTree(ctx, tx, *stored); err != nil {
		return nil, err
	}
	stored.HandedOverFrom = stored.Tree
	if !carryGate {
		return nil, nil
	}
	gates, err := a.store.GatesOf(ctx, tx, stored.Tree)
	if err != nil {
		return nil, fmt.Errorf("read the gate %s leaves: %w", stored.Key, err)
	}
	return gates, nil
}

func (a *Admission) carryLeftTree(ctx context.Context, tx pgx.Tx, key, oldTree string) error {
	if err := a.store.DeleteHandover(ctx, tx, key); err != nil {
		return err
	}
	project, err := claim.ProjectToken(a.project)
	if err != nil {
		return fmt.Errorf("carry the experiments of %s: %w", key, err)
	}
	if _, err := a.store.CarryAssignments(ctx, tx, project, key, oldTree, a.declaredAssignments()); err != nil {
		return err
	}
	return nil
}

func (a *Admission) endTreeGeneration(ctx context.Context, tx pgx.Tx, tree string, generation uint64) error {
	if err := a.store.CancelTreeHandovers(ctx, tx, tree, generation); err != nil {
		return err
	}
	if err := a.releaseTreeSlots(ctx, tx, tree); err != nil {
		return fmt.Errorf("end generation %d of %s: %w", generation, tree, err)
	}
	return nil
}

func (a *Admission) carryGateTo(ctx context.Context, tx pgx.Tx, root record.Issue, gates map[record.DesignStep]record.DesignGate) error {
	if len(gates) > 0 {
		held, err := a.store.GatesOf(ctx, tx, root.Key)
		if err != nil {
			return fmt.Errorf("read the gates of %s: %w", root.Key, err)
		}
		for _, gate := range gates {
			carried, err := a.carriedGate(ctx, tx, root.Key, gate)
			if err != nil {
				return fmt.Errorf("carry gate to %s: %w", root.Key, err)
			}
			if carried == nil {
				continue
			}
			if err := a.store.PutGate(ctx, tx, *carried); err != nil {
				return fmt.Errorf("carry gate to %s: %w", root.Key, err)
			}
		}
		if err := a.store.BaselineTold(ctx, tx, root.Key, root.Key, a.now()); err != nil {
			return fmt.Errorf("take the baseline of %s's architect: %w", root.Key, err)
		}
		if err := record.PublishChangedGates(ctx, a.store, tx, a.engine.GatedSteps(), root.Key, held, a.now()); err != nil {
			return fmt.Errorf("publish the gates carried to %s: %w", root.Key, err)
		}
	}
	return a.store.PutHandedOverRoot(ctx, tx, record.HandedOverRoot{Issue: root.Key, Generation: root.Generation, GateCarried: len(gates) > 0})
}

func (a *Admission) strandedRequest(ctx context.Context, tx pgx.Tx, stored record.Issue, status string, request workflow.Request) error {
	if status != "todo" || stored.Status == "todo" || claim.IsTreeRoot(stored.Key, stored.Tree) {
		return nil
	}
	if stored.Phase != phase.Done && stored.Phase != phase.Verifying {
		return nil
	}
	inPlace, err := a.engine.RequestInPlace(ctx, tx, stored)
	if err != nil || inPlace {
		return err
	}
	route, err := a.engine.RouteRequest(ctx, tx, stored, request)
	if err != nil || route != workflow.RequestStartsChange {
		return err
	}
	return a.engine.KeepRequest(ctx, tx, stored, request)
}

func (a *Admission) applyMergeRead(ctx context.Context, tx pgx.Tx, fact intake.MergeRead) error {
	stored, request, standing, err := a.engine.MergeReadRequest(ctx, tx, fact)
	if err != nil || !standing {
		return err
	}
	inPlace, err := a.engine.RequestInPlace(ctx, tx, stored)
	if err != nil || inPlace {
		return err
	}
	if err := a.store.CancelMergeRead(ctx, tx, stored.Key); err != nil {
		return err
	}
	if !claim.IsTreeRoot(stored.Key, stored.Tree) && !stored.HandedOver {
		return a.engine.KeepRequest(ctx, tx, stored, request)
	}
	o := observed{Title: stored.Title, Parent: deref(stored.Parent), Rank: stored.Rank, Priority: stored.Priority, Resolved: stored.Resolved,
		Status: "todo", Shown: stored.DispatchStatus, Ancestry: stored.Ancestry, HandedOver: stored.HandedOver, Seq: stored.LastDispatchSeq}
	return a.continueChange(ctx, tx, stored, o, request)
}
