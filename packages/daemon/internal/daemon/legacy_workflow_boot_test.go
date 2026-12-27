package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func (w *workflowRuntime) replayTerminal(ctx context.Context, claims []supervise.Claim, budget time.Duration) error {
	var terminal []supervise.Claim
	var ids []string
	for _, c := range claims {
		if (c.State != supervise.StateReady && c.State != supervise.StateFailed) || c.Role == claim.RoleController {
			continue
		}
		terminal = append(terminal, c)
		ids = append(ids, terminalEventID(c, c.State))
	}
	read, cancel := pg.BoundAfterAcquire(ctx, replayAcquire, budget)
	applied, err := intake.Applied(read, w.pool, terminalSource, ids)
	cancel()
	if err != nil {
		return fmt.Errorf("replay the stored claims' terminal facts: %w", err)
	}
	var unapplied []supervise.Claim
	for i, c := range terminal {
		if !applied[ids[i]] {
			unapplied = append(unapplied, c)
		}
	}
	if len(unapplied) > 0 {
		w.log.Info("legion daemon is replaying the terminal facts no daemon applied", "count", len(unapplied), "terminalClaims", len(terminal))
	}
	for _, c := range unapplied {
		if w.heldBack(terminalFact(c, c.State)) {
			continue
		}
		fact, cancel := pg.BoundAfterAcquire(ctx, replayAcquire, budget)
		err := w.applyTerminal(fact, c, c.State)
		ends := err != nil && replayEnds(ctx, fact, err)
		cancel()
		if ends {
			return err
		}
		if err != nil {
			w.terminalUnapplied(ctx, c, c.State, err)
		}
	}
	return nil
}

func (w *workflowRuntime) booted(ctx context.Context, bootID int64) error {
	return w.applyBoot(ctx, intake.DaemonBooted{Boot: bootID, Links: w.readLinksAtBoot(ctx)})
}

func (w *workflowRuntime) applyBoot(ctx context.Context, fact intake.DaemonBooted) error {
	source, eventID := w.bootFact(fact.Boot)
	for {
		_, err := intake.ApplyFact(ctx, w.pool, source, eventID, fact, w.handlers...)
		if err == nil {
			break
		}
		var held *intake.KeptReviewHold
		without, left := fact, false
		if errors.As(err, &held) {
			without, left = intake.BootWithout(fact, held)
		}
		if !left {
			return fmt.Errorf("apply the boot of %s: %w", w.dispatchProject, err)
		}
		w.log.Warn("legion daemon's boot leaves out a pull request a kept review holds back; it stays unrecorded with its facts kept, and its link read is queued",
			"source", source, "event_id", eventID, "repo", held.PullRequest.Repo, "number", held.PullRequest.Number, "error", err)
		fact = without
	}
	if fact.Links != nil {
		for _, read := range fact.Links.Reads {
			if read.Branch != "" {
				w.setLinkHead(read.Repo, read.Number, read.BaseRepo, read.Branch)
			}
		}
	}
	return nil
}

func (w *workflowRuntime) bootFact(bootID int64) (source, eventID string) {
	return "daemon", fmt.Sprintf("boot:%s:%d", w.dispatchProject, bootID)
}

func (w *workflowRuntime) repairOwnersAcceptances(ctx context.Context) error {
	id := "owners-acceptance-repair:" + w.dispatchProject
	if _, err := intake.ApplyFact(ctx, w.pool, "daemon", id, intake.OwnersAcceptanceRepair{}, w.handlers...); err != nil {
		return fmt.Errorf("repair the owners' acceptances of %s a release before left: %w", w.dispatchProject, err)
	}
	return nil
}

func (w *workflowRuntime) openUncountedRuns(ctx context.Context) error {
	if err := store.TransactScoped(ctx, w.pool, "open the uncounted runs", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		opened, err := w.engine.OpenUncountedRuns(ctx, tx)
		if err != nil {
			return err
		}
		if opened != 0 {
			pg.OnCommit(ctx, func() { w.log.Info("opened the runs a start of an earlier release began", "count", opened) })
		}
		unproved, err := w.records.UnprovedSignOffs(ctx, tx, w.dispatchProject)
		if err != nil {
			return err
		}
		pg.OnCommit(ctx, func() { w.log.Info(unprovedSignOffsLine, "count", unproved) })
		queued, err := w.records.QueueOpenAttestations(ctx, tx, w.dispatchProject)
		if err != nil {
			return err
		}
		if queued != 0 {
			pg.OnCommit(ctx, func() { w.log.Info("queued the attestations of open runs onto Dispatch", "count", queued) })
		}
		return nil
	}); err != nil {
		return fmt.Errorf("open the runs of %s no start of this release counted: %w", w.dispatchProject, err)
	}
	return nil
}

const unprovedSignOffsLine = "sign-offs an earlier release made that the records prove neither owed nor used; the merger's start each owes receives no sign-off mark"

func (w *workflowRuntime) repairOpenChecks(ctx context.Context) error {
	if err := store.TransactScoped(ctx, w.pool, "repair the open production checks", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		before, known, err := store.PreviousBootRelease(ctx, tx, w.dispatchProject, w.bootRecord)
		if err != nil {
			return err
		}
		if known && w.release != "" && before == w.release {
			pg.OnCommit(ctx, func() {
				w.log.Info("the boot ran the release the project's last boot ran, so it repaired no open production check", "release", w.release)
			})
			return store.RecordBootRelease(ctx, tx, w.bootRecord, w.release)
		}
		looks, generations, err := w.engine.RepairOpenChecks(ctx, tx)
		if err != nil {
			return err
		}
		if looks != 0 || generations != 0 {
			pg.OnCommit(ctx, func() {
				w.log.Info("gave open production check looks a look id and a new task, and open checks the generation they opened at",
					"looks", looks, "generations", generations)
			})
		}
		return store.RecordBootRelease(ctx, tx, w.bootRecord, w.release)
	}); err != nil {
		return fmt.Errorf("repair the open production checks of %s: %w", w.dispatchProject, err)
	}
	return nil
}
