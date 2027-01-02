package daemon

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (w *workflowRuntime) queueGatedStepsPublish(ctx context.Context) error {
	publish := record.GatedStepsPublish{Project: w.dispatchProject, Steps: w.gatedSteps}
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		return w.records.EnqueueGatedSteps(ctx, tx, publish, time.Now().UTC())
	}); err != nil {
		return fmt.Errorf("queue the gated-steps publish of %s: %w", w.dispatchProject, err)
	}
	return nil
}

func (w *workflowRuntime) enqueueProjectController(ctx context.Context, tx pgx.Tx) error {
	return w.records.EnqueueProjectController(ctx, tx, w.dispatchProject, time.Now().UTC())
}

func (w *workflowRuntime) queueRecordedGatesPublish(ctx context.Context) error {
	now := time.Now().UTC()
	queued, seeded := 0, 0
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		all, err := w.records.PublicationIssues(ctx, tx, w.dispatchProject)
		if err != nil {
			return err
		}
		keysOfAll := make([]string, 0, len(all))
		recorded := make(map[string]bool, len(all))
		for _, issue := range all {
			recorded[issue.Key] = true
			keysOfAll = append(keysOfAll, issue.Key)
		}
		gates, err := w.records.Gates(ctx, tx, keysOfAll)
		if err != nil {
			return err
		}
		var pending, closed []record.DesignGate
		var keys []string
		for _, item := range all {
			if item.DispatchStatus == record.DoneStatus {
				continue
			}
			issue := item.Key
			var open *bool
			if recorded[item.Tree] {
				open = new((record.TreeGate{Steps: w.gatedSteps, Rows: gates[item.Tree]}).PublishedOpen())
			}
			publish := record.DesignGatesPublish{Issue: issue, Gates: record.GateDocuments(w.gatedSteps, gates[issue]), Open: open}
			if err := w.records.EnqueueDesignGates(ctx, tx, publish, now); err != nil {
				return err
			}
			for _, gate := range gates[issue] {
				wanted := false
				if gate.PendingOnBasis() {
					pending, wanted = append(pending, gate), true
				}
				if !record.GateOpen(gate) {
					closed, wanted = append(closed, gate), true
				}
				if wanted {
					keys = append(keys, issue)
				}
			}
		}
		if len(keys) == 0 {
			return nil
		}
		issues, err := record.ReadIssuesAndTreeRoots(ctx, tx, w.records, w.dispatchProject, keys)
		if err != nil {
			return err
		}
		generations := make(map[string]uint64, len(issues))
		for key, issue := range issues {
			generations[key] = issue.Generation
		}
		if queued, err = queueBasisSeeds(ctx, w.records, tx, pending, generations, now); err != nil {
			return err
		}
		seeded, err = record.EnqueueGateSeeds(ctx, tx, w.records, w.gatedSteps, closed, issues, now)
		return err
	}); err != nil {
		return fmt.Errorf("queue the recorded design-gates publications, pending-basis seeds and gate seeds of %s: %w", w.dispatchProject, err)
	}
	if queued > 0 {
		w.log.Info("legion workflow boot queued a pending-basis seed for each step waiting on an ancestor's request", "steps", queued)
	}
	if seeded > 0 {
		w.log.Info("legion workflow boot queued a gate seed for each closed step of a gated document in a tree in the workflow", "steps", seeded)
	}
	return nil
}

func queueBasisSeeds(ctx context.Context, records record.Store, tx pgx.Tx, gates []record.DesignGate, generations map[string]uint64, now time.Time) (int, error) {
	queued := 0
	for _, gate := range gates {
		generation, recorded := generations[gate.Issue]
		if !recorded {
			continue
		}
		seed, ok := basisSeedOf(gate, generation)
		if !ok {
			continue
		}
		row, err := record.NewOutboxRow(gate.Issue, seed, now)
		if err != nil {
			return queued, err
		}
		if err := records.Enqueue(ctx, tx, row); err != nil {
			return queued, err
		}
		queued++
	}
	return queued, nil
}

func basisSeedOf(gate record.DesignGate, generation uint64) (record.OutboxPayload, bool) {
	switch {
	case gate.PendingOnBasis():
		return record.PendingBasisSeedOf(gate, generation), true
	case gate.OnBasis():
		return record.GateSeed{ArtifactID: gate.ArtifactID, Step: gate.Step.OrSpec(), Version: gate.LatestVersion, Generation: generation}, true
	default:
		return nil, false
	}
}

func (w *workflowRuntime) queueBasisSeedsOfOtherProjects(ctx context.Context) {
	now := time.Now().UTC()
	queued := 0
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		gates, err := w.records.GatesOnBasisOfOtherProjects(ctx, tx, w.dispatchProject)
		if err != nil || len(gates) == 0 {
			return err
		}
		keys := make([]string, 0, len(gates))
		for _, gate := range gates {
			keys = append(keys, gate.Issue)
		}
		roots, err := w.records.IssuesOf(ctx, tx, w.dispatchProject, slices.Compact(keys))
		if err != nil {
			return err
		}
		generations := make(map[string]uint64, len(roots))
		for _, root := range roots {
			if !record.Stopped(root) {
				generations[root.Key] = root.Generation
			}
		}
		seeding, err := w.records.QueuedSeedSteps(ctx, tx, w.dispatchProject)
		if err != nil {
			return err
		}
		gates = slices.DeleteFunc(gates, func(gate record.DesignGate) bool {
			seed, ok := basisSeedOf(gate, 0)
			if !ok {
				return false
			}
			_, seeded := seeding[record.SeedStep{Issue: gate.Issue, Kind: seed.OutboxKind(), Step: gate.Step.OrSpec()}]
			return seeded
		})
		queued, err = queueBasisSeeds(ctx, w.records, tx, gates, generations, now)
		return err
	}); err != nil {
		w.log.Warn("the controller tick could not queue the seeds of the steps resting on an issue of another project; the next tick reads them again", "error", err)
		return
	}
	if queued > 0 {
		w.log.Info("the controller tick queued a seed for each step resting on an issue of another project", "steps", queued)
	}
}

const roleHoldersPublishWindow = 7 * 24 * time.Hour

func (w *workflowRuntime) queueRoleHoldersPublish(ctx context.Context) error {
	now := time.Now().UTC()
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		issues, err := w.records.RecentClaimIssues(ctx, tx, w.dispatchProject, now.Add(-roleHoldersPublishWindow), now)
		if err != nil {
			return err
		}
		for _, issue := range issues {
			if err := w.enqueueRoleHolders(ctx, tx, issue, now); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("queue the role-holder publications of %s: %w", w.dispatchProject, err)
	}
	return nil
}

func (w *workflowRuntime) roleHoldersChanged(ctx context.Context, c supervise.Claim) error {
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		return w.enqueueRoleHolders(ctx, tx, c.Issue, time.Now().UTC())
	}); err != nil {
		return fmt.Errorf("queue the role-holder publication of %s: %w", c.Issue, err)
	}
	return nil
}

func (w *workflowRuntime) enqueueRoleHolders(ctx context.Context, tx pgx.Tx, issue string, nextAt time.Time) error {
	if !claim.KeyOfProject(w.dispatchProject, issue) {
		return nil
	}
	if _, err := store.EnqueueRoleHolders(ctx, tx, w.dispatchProject, issue, nextAt); err != nil {
		return err
	}
	pg.OnCommit(ctx, func() { w.wakeRoleHolders(issue) })
	return nil
}

func (w *workflowRuntime) wakeRoleHolders(issue string) {
	w.wakeOutbox(issue, record.OutboxKindRoleHoldersPublish)
}

func (w *workflowRuntime) wakeClaimRelease(issue string) {
	w.wakeOutbox(issue, record.OutboxKindClaimRelease)
}

func (w *workflowRuntime) wakeTaskLaunchExecution(issue string) {
	w.wakeOutbox(issue, record.OutboxKindTaskLaunchExecution)
}
