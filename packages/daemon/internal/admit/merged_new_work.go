package admit

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

func (a *Admission) continueChange(ctx context.Context, tx pgx.Tx, stored record.Issue, o observed, request workflow.Request) error {
	carry, err := a.engine.ChangeCarry(ctx, tx, stored)
	if err != nil {
		return err
	}
	oldGeneration := stored.Generation
	stored.Project, stored.Title, stored.HandedOver = a.project, o.Title, true
	stored.Rank = o.Rank
	stored.ShowPriority(o.Priority, o.Resolved, o.PrioritySeq)
	stored.Status, stored.DispatchStatus = "todo", "todo"
	stored.TodoMoveSeq = max(stored.TodoMoveSeq, o.TodoMove)
	stored.LingerUntil = nil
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
	started, err := a.engine.StartRequestedChange(ctx, tx, stored.Key, request, workflow.ChangePlace{Tree: stored.Key, Carry: carry})
	if err != nil {
		return fmt.Errorf("start the next change of %s: %w", stored.Key, err)
	}
	if started != nil {
		pg.OnCommit(ctx, func() {
			a.log.Info("admission: a request on a merged issue starts its next change", "issue", started.Key, "tree", started.Tree,
				"generation", started.Generation, "from_tree", stored.Tree)
		})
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

func (a *Admission) readmitHanded(ctx context.Context, tx pgx.Tx, stored record.Issue, o observed) error {
	return a.readmit(ctx, tx, stored, o, stored.Phase != phase.Done && stored.CarriesRun())
}

func (a *Admission) readmitOrphan(ctx context.Context, tx pgx.Tx, stored record.Issue, o observed) error {
	if stored.Phase == phase.Verifying {
		return a.readmit(ctx, tx, stored, o, false)
	}
	return a.readmitHanded(ctx, tx, stored, o)
}
