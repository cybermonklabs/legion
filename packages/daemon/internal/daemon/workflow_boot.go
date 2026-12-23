package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	coredaemon "github.com/sjawhar/legion/daemon/internal/core/daemon"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func (w *workflowRuntime) recordBoot(ctx context.Context, st *store.Store, run string, settings api.Settings) error {
	var reset record.GateReset
	var schemaVersion int64
	startedAt := time.Now().UTC()
	id, err := st.RecordWorkflowBoot(ctx, w.dispatchProject, startedAt, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if reset, err = record.ResetGatesAfterEarlierRelease(ctx, tx, w.records, w.dispatchProject, w.gatedSteps, startedAt); err != nil {
			return err
		}
		version, err := st.SchemaVersionTx(ctx, tx)
		if err != nil {
			return fmt.Errorf("read the schema version of the boot event: %w", err)
		}
		schemaVersion = int64(version)
		return w.queueStateBoot(ctx, tx, run, settings, schemaVersion, reset.Moved)
	})
	if err != nil {
		return err
	}
	w.bootRecord, w.bootStore, w.bootSchemaVersion = id, st, schemaVersion
	w.engine.AwaitBoot(w.bootFact(id))
	if reset.EarlierBoot != 0 {
		w.log.Info("legion workflow boot found that an earlier release, or this release without the workflow, booted since this release's last boot with it, and put the project's design gates in version mode",
			"earlierBoot", reset.EarlierBoot, "boot", id, "rowsReset", reset.Rows, "gateSeeds", reset.Seeds, "issuesWithMovedAnswers", len(reset.Moved))
	}
	return nil
}

func (w *workflowRuntime) takeBoot() int64 {
	id := w.bootRecord
	w.bootRecord = 0
	return id
}

func (w *workflowRuntime) stampRecordedBoot() {
	id := w.bootRecord
	if id == 0 {
		return
	}
	w.bootRecord = 0
	if err := stampBoot(context.Background(), w.bootStore, id); err != nil {
		w.log.Error("legion daemon could not stamp the end of the boot it recorded", "project", w.dispatchProject, "boot", id, "error", err)
	}
}

const gatewayClassBootLine = "legion workflow boot queued a gateway-class write for each Sandbox whose mark differs from its target's"

func (w *workflowRuntime) queueGatewayClassBoot(ctx context.Context, marks runtime.GatewayClassWriter) error {
	differences, err := marks.GatewayClassDifferences(ctx)
	if err != nil {
		return fmt.Errorf("read the gateway-class marks of %s's Sandboxes at boot %d: %w", w.dispatchProject, w.bootRecord, err)
	}
	if err := w.enqueueGatewayClass(ctx, differences...); err != nil {
		return err
	}
	w.log.Info(gatewayClassBootLine, "project", w.dispatchProject, "boot", w.bootRecord, "rows", len(differences))
	return nil
}

func (w *workflowRuntime) enqueueGatewayClass(ctx context.Context, targets ...runtime.GatewayClassTarget) error {
	if len(targets) == 0 {
		return nil
	}
	now := time.Now().UTC()
	rows := make([]record.OutboxRow, 0, len(targets))
	for _, target := range targets {
		row, err := gatewayClassRow(w.dispatchProject, target, now)
		if err != nil {
			return fmt.Errorf("queue the gateway-class write of %+v: %w", target, err)
		}
		rows = append(rows, row)
	}
	return store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, row := range rows {
			if err := w.records.Enqueue(ctx, tx, row); err != nil {
				return fmt.Errorf("queue the gateway-class write keyed %s: %w", row.Issue, err)
			}
		}
		return nil
	})
}

func (w *workflowRuntime) startGatewayClassLane(ctx context.Context, marks runtime.GatewayClassWriter) error {
	if err := marks.SetGatewayClassBoot(w.bootRecord); err != nil {
		return fmt.Errorf("tell the runtime boot %d's id for the gateway-class mark: %w", w.bootRecord, err)
	}
	runner := &outbox{pool: w.pool, records: w.records, project: w.projectID, dispatchProject: w.dispatchProject, log: w.log,
		now: time.Now, clock: supervise.RealClock{}, sweepEvery: w.outboxSweep, marks: marks,
		runs: func(lane record.OutboxLane) bool { return lane == record.LaneGatewayClass }}
	running, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	w.gatewayClassLane.Store(runner)
	go func() {
		defer close(done)
		runner.Run(pg.Worker(running, pg.ClassSupervise))
	}()
	w.stopGatewayClassLane = sync.OnceFunc(func() {
		cancel()
		<-done
	})
	return nil
}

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
		fact, cancel := pg.BoundAfterAcquire(ctx, replayAcquire, budget)
		err := w.applyTerminal(fact, c, c.State)
		cancel()
		if err != nil {
			return err
		}
	}
	return nil
}

const replayAcquire = 30 * time.Second

const (
	bootRetryFirst = time.Second
	bootRetryMax   = 30 * time.Second
)

func (w *workflowRuntime) runBooted(ctx context.Context, bootID int64) {
	retryUntilApplied(ctx, w.log, bootRetryFirst, bootRetryMax, func(ctx context.Context) error {
		if err := w.booted(ctx, bootID); err != nil {
			return err
		}
		return w.repairOwnersAcceptances(ctx)
	})
}

func retryUntilApplied(ctx context.Context, log *slog.Logger, first, most time.Duration, apply func(context.Context) error) {
	wait := first
	for attempt := 1; ; attempt++ {
		err := apply(ctx)
		if err == nil || ctx.Err() != nil {
			return
		}
		log.Error("legion daemon could not apply its boot; retrying", "attempt", attempt, "retryIn", wait, "error", err)
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		wait = min(2*wait, most)
	}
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

func (w *workflowRuntime) owedTaskDelivered(ctx context.Context, issue string, id core.EffectID, at time.Time) error {
	e := coreworkflow.NewDelivered(workflowcore.TimeOf(at), id)
	_, err := w.runner.Apply(ctx, issue, workflowcore.DeliveredKey(id), coredaemon.WorkflowCoreEvent(issue, e))
	return err
}

func (w *workflowRuntime) deliverCorePoint(ctx context.Context, issue string, p record.CorePoint) error {
	point, err := workflowcore.PointOf(issue, p)
	if err != nil {
		return err
	}
	if _, err = w.runner.DeliverPoint(ctx, point); errors.Is(err, corerun.ErrPointHeld) {
		return fmt.Errorf("%w: %w", wait.ErrWaiting, err)
	}
	return err
}

func (w *workflowRuntime) workflowCore(_ record.Store, engine *workflow.Engine) workflow.CoreEvents {
	adapter := workflowcore.New(w.records, engine)
	limits := w.coreLimits
	if limits == (coredaemon.Limits{}) {
		limits = coredaemon.DefaultLimits()
	}
	w.runner = workflowcore.RunnerUnder(w.pool, adapter, limits).WithClock(engine)
	return workflowcore.NewEvents(w.runner, adapter)
}

// CensusCore is the workflow core of a census's engine (CensusRead.Engine, workflow.CoreDoor): the
// adapter over the engine's store and writes, and the core's runner over pool on the engine's
// clock, as workflowCore builds the daemon's.
func CensusCore(pool *store.Pool) workflow.CoreDoor {
	return func(records record.Store, engine *workflow.Engine) workflow.CoreEvents {
		adapter := workflowcore.New(records, engine)
		return workflowcore.NewEvents(workflowcore.Runner(pool, adapter).WithClock(engine), adapter)
	}
}

func (w *workflowRuntime) repairOwnersAcceptances(ctx context.Context) error {
	id := "owners-acceptance-repair:" + w.dispatchProject
	if _, err := intake.ApplyFact(ctx, w.pool, "daemon", id, intake.OwnersAcceptanceRepair{}, w.handlers...); err != nil {
		return fmt.Errorf("repair the owners' acceptances of %s a release before left: %w", w.dispatchProject, err)
	}
	return nil
}

func (w *workflowRuntime) repairCutoverMergers(ctx context.Context) error {
	result, err := intake.ApplyFact(ctx, w.pool, "daemon", "cutover-merger-repair:"+w.dispatchProject, intake.CutoverMergerRepair{}, w.handlers...)
	if err != nil {
		return fmt.Errorf("apply the cutover merger repair of %s: %w", w.dispatchProject, err)
	}
	if result.Duplicate {
		w.log.Info("cutover merger repair: owed a start to 0 mergers; the repair ran at an earlier boot", "count", 0, "issues", []string{})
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
