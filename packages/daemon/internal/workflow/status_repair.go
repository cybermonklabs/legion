package workflow

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func (e *Engine) correctStatuses(ctx context.Context, tx pgx.Tx, issues []record.Issue,
	running map[string]struct{}, trigger string) error {
	swept, err := e.store.SweepStatusWrites(ctx, tx, e.cfg.Project)
	if err != nil {
		return err
	}
	pg.OnCommit(ctx, func() {
		e.log.Debug("workflow: the status repair retired the identities of next changes' todo writes the record passed", "trigger", trigger,
			"swept", swept)
	})
	pendingWrites, err := e.store.PendingStatusWrites(ctx, tx, e.cfg.Project)
	if err != nil {
		return err
	}
	hasPendingWrite := make(map[string]bool, len(pendingWrites))
	for _, row := range pendingWrites {
		hasPendingWrite[row.Issue] = true
	}
	queuedSeeds, err := e.store.QueuedSeedSteps(ctx, tx, e.cfg.Project)
	if err != nil {
		return err
	}
	passedOver, pending, accepting, seeding := []string{}, []string{}, []string{}, []string{}
	queued := 0
	for _, issue := range issues {
		if !record.InWorkflow(issue) {
			continue
		}
		want := PhaseStatus(issue.Phase)
		if want == "" || issue.DispatchStatus == "" || record.OutOfWorkflow(issue.DispatchStatus) || issue.DispatchStatus == want {
			continue
		}
		if issue.Phase == phase.Verifying && issue.Status == issue.DispatchStatus {
			continue
		}
		if e.cfg.IssueLocks.Accepting(issue.Key) {
			accepting = append(accepting, issue.Key)
			continue
		}
		if _, runs := running[issue.Tree]; !runs {
			passedOver = append(passedOver, issue.Key)
			continue
		}
		if hasPendingWrite[issue.Key] {
			pending = append(pending, issue.Key)
			continue
		}
		seeded, err := e.waitingSeedQueued(ctx, tx, issue, queuedSeeds)
		if err != nil {
			return err
		}
		if seeded {
			seeding = append(seeding, issue.Key)
			continue
		}
		if err := e.enqueue(ctx, tx, issue.Key, record.OrdinaryStatusWrite(want, issue.DispatchStatus, "")); err != nil {
			return err
		}
		recorded := issue.DispatchStatus
		if issue.Status != want {
			issue.Status = want
			if err := e.WriteIssue(ctx, tx, issue); err != nil {
				return err
			}
		}
		queued++
		e.logOnCommit(ctx, "workflow: the status repair queues the status of the issue's phase", "issue", issue.Key,
			"phase", issue.Phase, "recorded", recorded, "wrote", want)
	}
	slices.Sort(passedOver)
	slices.Sort(pending)
	slices.Sort(accepting)
	slices.Sort(seeding)
	e.logOnCommit(ctx, "workflow: the status repair ran", "trigger", trigger, "queued", queued,
		"passedOver", passedOver, "pending", pending, "accepting", accepting, "seeding", seeding)
	return nil
}

func (e *Engine) waitingSeedQueued(ctx context.Context, tx pgx.Tx, issue record.Issue, queued map[record.SeedStep]struct{}) (bool, error) {
	if !record.AcceptedStatus(issue.DispatchStatus) {
		return false, nil
	}
	waiting, err := PendingOn(ctx, e.store, tx, issue.Key)
	if err != nil {
		return false, err
	}
	for _, gate := range waiting {
		if !e.gatesStep(gate.Step) {
			continue
		}
		if _, seeded := queued[record.SeedStep{Issue: gate.Issue, Kind: record.OutboxKindPendingBasisSeed, Step: gate.Step.OrSpec()}]; seeded {
			return true, nil
		}
	}
	return false, nil
}

func (e *Engine) statusRepairTick(ctx context.Context, tx pgx.Tx) (intake.Result, error) {
	issues, err := e.store.LiveIssues(ctx, tx, e.cfg.Project)
	if err != nil {
		return intake.Result{}, err
	}
	running, err := record.ReadRunningRoots(ctx, tx, e.store, e.cfg.Project, issues, e.cfg.Steps)
	if err != nil {
		return intake.Result{}, err
	}
	if err := e.correctStatuses(ctx, tx, issues, running, "tick"); err != nil {
		return intake.Result{}, err
	}
	if err := e.judgeEachOnChecks(ctx, tx, issues); err != nil {
		return intake.Result{}, err
	}
	if err := e.tellEachStanding(ctx, tx, issues); err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, e.tellEachMergeUnread(ctx, tx)
}
