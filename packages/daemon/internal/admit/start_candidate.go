package admit

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// startNewCandidate is the ordinary queued-root/first-phase execution path.
// Its caller selects a normally eligible candidate and judges capacity. Lifecycle
// authority remains here, shared with Force start. A force permit is granted
// before grantSlot, whose store otherwise supplies an admission permit.
func (a *Admission) startNewCandidate(ctx context.Context, tx pgx.Tx, candidate record.LineEntry, slots []record.Slot, issues []record.Issue, rows map[string]blockers.Row, facts record.LineFacts, permit *record.RunPermit) (*record.Slot, *intake.Refusal, error) {
	issue := candidate.Issue
	if candidate.Kind != record.LineQueuedRoot && candidate.Kind != record.LineFirstPhase {
		return nil, nil, fmt.Errorf("%s is not a new-run candidate", issue.Key)
	}
	if candidate.Kind == record.LineQueuedRoot {
		project, err := claim.ProjectToken(a.project)
		if err != nil {
			return nil, nil, fmt.Errorf("open admission lifecycle of %s: %w", issue.Key, err)
		}
		lifecycle, err := a.store.OpenTreeLifecycle(ctx, tx, project, issue.Tree, treelifecycle.AuthorityWorkflow)
		if err != nil {
			if errors.Is(err, treelifecycle.ErrCleanupReserved) {
				a.log.Info("admission waits for tree cleanup", "issue", issue.Key, "tree", issue.Tree)
				return nil, intake.ForceStartRefusal("FORCE_START_TREE_CLEANUP", "tree cleanup holds this issue"), nil
			}
			if errors.Is(err, treelifecycle.ErrAuthorityHeld) {
				a.log.Warn("admission waits for its tree's other authority", "issue", issue.Key, "tree", issue.Tree, "error", err)
				return nil, intake.ForceStartRefusal("FORCE_START_TREE_CLEANUP", "another lifecycle authority holds this issue"), nil
			}
			return nil, nil, fmt.Errorf("open admission lifecycle of %s: %w", issue.Key, err)
		}
		if lifecycle.Created {
			if err := a.drawExperiments(ctx, tx, issue.Tree, config.ExperimentTree); err != nil {
				return nil, nil, err
			}
		}
	}
	if permit != nil {
		granted, err := a.store.GrantRunPermit(ctx, tx, issue.Key, *permit)
		if err != nil {
			return nil, nil, err
		}
		if !granted {
			return nil, nil, fmt.Errorf("force start of %s did not grant permission to generation %d", issue.Key, issue.Generation)
		}
	}
	now := a.now()
	var slot *record.Slot
	if slotFor(candidate, facts) {
		granted, err := a.grantSlot(ctx, tx, issue, slots, now)
		if err != nil {
			return nil, nil, err
		}
		slot = &granted
	} else if permit == nil && !record.Continues(issue) {
		// A new run can bring its row or stand in a phase that needs none.
		// Promotion still grants permission for its later starts.
		if _, err := a.store.GrantRunPermit(ctx, tx, issue.Key, record.RunPermit{Generation: issue.Generation,
			GrantedAt: now, Source: record.RunPermitAdmission}); err != nil {
			return nil, nil, err
		}
	}
	if candidate.Kind == record.LineFirstPhase {
		return slot, nil, a.engine.StartFirstPhase(ctx, tx, issue, rows[issue.Key].Blockers)
	}
	carriedSlot := candidate.Holds && issue.HandedOverFrom != "" && issue.Phase == phase.Implementing
	issue.Status, issue.Ancestry, issue.HandedOverFrom = "in_progress", nil, ""
	if err := a.engine.WriteIssue(ctx, tx, issue); err != nil {
		return nil, nil, fmt.Errorf("record admitted issue %s: %w", issue.Key, err)
	}
	if err := a.store.MarkIssueMoved(ctx, tx, issue.Key, now); err != nil {
		return nil, nil, err
	}
	if err := a.enqueue(ctx, tx, issue.Key, record.OrdinaryStatusWrite("in_progress", "todo", ""), now); err != nil {
		return nil, nil, err
	}
	// A next change of the root hands nothing out: its architect's run stands, and the start below
	// resumes it.
	if !record.OnNextChange(issue) {
		if err := a.store.StartHandout(ctx, tx, issue.Key); err != nil {
			return nil, nil, fmt.Errorf("record admitted issue %s: %w", issue.Key, err)
		}
	}
	if err := a.enqueue(ctx, tx, issue.Key, record.IssueBranchOf(issue), now); err != nil {
		return nil, nil, err
	}
	if err := a.engine.StartPromotedArchitect(ctx, tx, issue); err != nil {
		return nil, nil, fmt.Errorf("start the architect of %s: %w", issue.Key, err)
	}
	// A newly force-started run carries no earlier work. Only normal promotion
	// returns a re-admitted tree's owed members, in its existing handout order.
	if permit == nil {
		if err := a.returnOwedMembers(ctx, tx, issue, issues, facts.OwedRows, carriedSlot, now); err != nil {
			return nil, nil, err
		}
	}
	return slot, nil, nil
}
