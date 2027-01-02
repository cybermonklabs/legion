package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/callerrecord"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	coredaemon "github.com/sjawhar/legion/daemon/internal/core/daemon"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func (w *workflowRuntime) recordBoot(ctx context.Context, st *store.Store, run string, settings api.Settings) error {
	w.selectedClaims = installSelectedClaimPublication(st, w.dispatchProject, w.projectID, w.clockNow, w)
	var reset record.GateReset
	var schemaVersion int64
	startedAt := time.Now().UTC()
	id, err := st.RecordWorkflowBoot(ctx, w.dispatchProject, startedAt, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if reset, err = record.ResetGatesAfterEarlierRelease(ctx, tx, w.records, w.dispatchProject, w.gatedSteps, startedAt); err != nil {
			return err
		}
		if err := recordTaskEndsToldFrom(ctx, tx, w.dispatchProject, startedAt); err != nil {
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
	if err := w.initFlowBoot(ctx, st, startedAt); err != nil {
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

// initFlowBoot records the project's first flow boot once (record.Store.InitFlowBoot). The flow
// record begins there, and the first insert seeds the deliveries and the issues that stood before it.
// The legacy boot fact did this; since the task workflow, the boot's record does.
func (w *workflowRuntime) initFlowBoot(ctx context.Context, st *store.Store, at time.Time) error {
	if err := store.TransactScoped(ctx, st.Pool(), "record the project's first flow boot", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		return w.records.InitFlowBoot(ctx, tx, w.dispatchProject, at)
	}); err != nil {
		return fmt.Errorf("record the first flow boot of %s: %w", w.dispatchProject, err)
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

func (w *workflowRuntime) startGatewayClassLane(ctx context.Context, marks runtime.GatewayClassWriter, callers *callerrecord.Keeper) error {
	if marks != nil {
		if err := marks.SetGatewayClassBoot(w.bootRecord); err != nil {
			return fmt.Errorf("tell the runtime boot %d's id for the gateway-class mark: %w", w.bootRecord, err)
		}
	}
	runner := &outbox{pool: w.pool, records: w.records, project: w.projectID, dispatchProject: w.dispatchProject, log: w.log,
		now: time.Now, clock: supervise.RealClock{}, sweepEvery: w.outboxSweep, marks: marks,
		runs: gatewayClassLaneOnly}
	if callers != nil {
		runner.callers = callers
	}
	running, cancel := context.WithCancel(ctx)
	var done sync.WaitGroup
	w.gatewayClassLane.Store(runner)
	done.Go(func() { runner.Run(pg.Worker(running, pg.ClassSupervise)) })
	if callers != nil {
		done.Go(func() { callers.Run(running) })
	}
	w.stopGatewayClassLane = sync.OnceFunc(func() {
		cancel()
		done.Wait()
	})
	return nil
}

const replayAcquire = 30 * time.Second

const taskCustodyTerminalLine = "legion daemon leaves the terminal facts of claims in task custody to their task observation"

// replayTerminal does at the boot what follows a stored state and what a daemon that ended before it left undone: it
// applies the terminal facts that none applied, and it lets the notices go that wait for an architect that has
// said it is ready.
func (w *workflowRuntime) replayTerminal(ctx context.Context, claims []supervise.Claim, budget time.Duration) error {
	var terminal, owed []supervise.Claim
	var ids []string
	for _, c := range claims {
		if supervise.SaidReady(c.State) {
			w.claimReady(c)
		}
		switch {
		case stopsChildArchitect(c):
			owed, ids = append(owed, c), append(ids, terminalEventID(c, architectStopped))
		case (c.State == supervise.StateReady || supervise.IsGone(c.State)) && c.Role != claim.RoleController:
			terminal = append(terminal, c)
		}
	}
	custody, err := w.terminalCustody(ctx, terminal, budget)
	if err != nil {
		return fmt.Errorf("read the task custody of the stored claims' terminal facts: %w", err)
	}
	retros, err := w.custodyRetroAgents(ctx, terminal, custody, budget)
	if err != nil {
		return fmt.Errorf("read the open retros of the failed claims in task custody: %w", err)
	}
	var observed int
	retroOnly := make(map[claim.Token]bool)
	for _, c := range terminal {
		if custody[c.Token] {
			if w.life != nil && w.taskIssues != nil {
				go w.wakeTaskClaimSlot(w.life, c)
			}
			// The workflow can handle a child architect's terminal fact even when a task holds its claim.
			read, cancel := pg.BoundAfterAcquire(ctx, replayAcquire, budget)
			holds, err := w.ownsChildArchitectTerminal(read, c, c.State)
			cancel()
			if err != nil {
				return fmt.Errorf("read the task process custody of %s: %w", c.Token, err)
			}
			if !holds && (!supervise.IsGone(c.State) || !worksOpenRetro(retros, c)) {
				observed++
				continue
			}
			retroOnly[c.Token] = !holds
		}
		owed = append(owed, c)
		ids = append(ids, terminalEventID(c, c.State))
	}
	if observed > 0 {
		w.log.Info(taskCustodyTerminalLine, "count", observed)
	}
	read, cancel := pg.BoundAfterAcquire(ctx, replayAcquire, budget)
	applied, err := intake.Applied(read, w.pool, terminalSource, ids)
	cancel()
	if err != nil {
		return fmt.Errorf("replay the stored claims' terminal facts: %w", err)
	}
	var unapplied []supervise.Claim
	for i, c := range owed {
		if !applied[ids[i]] {
			unapplied = append(unapplied, c)
		} else if w.engine != nil && failedUnnamedArchitect(c) && !retroOnly[c.Token] {
			repairing, cancel := pg.BoundAfterAcquire(ctx, replayAcquire, budget)
			err := store.TransactScoped(w.engine.OpenFact(repairing), w.pool, "retry a failed child architect at boot", treelock.Exclusive(),
				func(ctx context.Context, tx pgx.Tx) error {
					return w.engine.RetryFailedChildArchitect(ctx, tx, c.Issue, c.Generation)
				})
			cancel()
			if err != nil {
				return err
			}
		}
	}
	if len(unapplied) > 0 {
		w.log.Info("legion daemon is replaying the terminal facts no daemon applied", "count", len(unapplied), "terminalClaims", len(owed))
	}
	for _, c := range unapplied {
		state := c.State
		if stopsChildArchitect(c) {
			state = architectStopped
		}
		if w.heldBack(terminalFact(c, state)) {
			continue
		}
		fact, cancel := pg.BoundAfterAcquire(ctx, replayAcquire, budget)
		err := w.applyTerminalOf(fact, c, state, retroOnly[c.Token])
		ends := err != nil && replayEnds(ctx, fact, err)
		cancel()
		if ends {
			return err
		}
		if err != nil {
			w.terminalUnapplied(ctx, c, state, err)
		}
	}
	return nil
}

func (w *workflowRuntime) terminalCustody(ctx context.Context, terminal []supervise.Claim, budget time.Duration) (map[claim.Token]bool, error) {
	if w.bootStore == nil || len(terminal) == 0 {
		return nil, nil
	}
	tokens := make([]claim.Token, 0, len(terminal))
	for _, c := range terminal {
		if c.Issue != "" {
			tokens = append(tokens, c.Token)
		}
	}
	read, cancel := pg.BoundAfterAcquire(ctx, replayAcquire, budget)
	defer cancel()
	return w.bootStore.TaskClaimsHeld(read, tokens)
}

// custodyRetroAgents reads which of the failed claims in task custody work an open retro, as failsAnOpenRetro reads
// one live. The workflow's boot ends the retros of the other failed claims that no fact ends any more
// (workflow's endRetrosOfFailedAgents).
func (w *workflowRuntime) custodyRetroAgents(ctx context.Context, terminal []supervise.Claim, custody map[claim.Token]bool, budget time.Duration) (map[store.RetroAgent]time.Time, error) {
	var tokens []claim.Token
	for _, c := range terminal {
		if custody[c.Token] && supervise.IsGone(c.State) && mayEndRetro(c) {
			tokens = append(tokens, c.Token)
		}
	}
	if len(tokens) == 0 {
		return nil, nil
	}
	read, cancel := pg.BoundAfterAcquire(ctx, replayAcquire, budget)
	defer cancel()
	return w.bootStore.OpenRetroAgents(read, tokens)
}

const (
	bootRetryFirst = time.Second
	bootRetryMax   = 30 * time.Second
)

func (w *workflowRuntime) runBooted(ctx context.Context, bootID int64) {
	retryUntilApplied(ctx, w.log, bootRetryFirst, bootRetryMax, "apply its boot", func(ctx context.Context) error {
		if err := w.booted(ctx, bootID); err != nil {
			return err
		}
		return w.repairOwnersAcceptances(ctx)
	})
}

func retryUntilApplied(ctx context.Context, log *slog.Logger, first, most time.Duration, what string, apply func(context.Context) error) {
	wait := first
	for attempt := 1; ; attempt++ {
		err := apply(ctx)
		if err == nil || ctx.Err() != nil {
			return
		}
		log.Error("legion daemon could not "+what+"; retrying", "attempt", attempt, "retryIn", wait, "error", err)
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
	return w.applyBoot(ctx, intake.DaemonBooted{Boot: bootID})
}

func (w *workflowRuntime) applyBoot(ctx context.Context, fact intake.DaemonBooted) error {
	source, eventID := w.bootFact(fact.Boot)
	if _, err := intake.ApplyFact(ctx, w.pool, source, eventID, fact, w.handlers...); err != nil {
		return fmt.Errorf("apply the boot of %s: %w", w.dispatchProject, err)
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
	if _, err := w.runner.DeliverPoint(ctx, point); err != nil {
		return err
	}
	if point.Kind != "start" || point.Point != string(coredaemon.PointUntil) {
		return nil
	}
	owned, err := store.ReadOnly(ctx, w.pool, "read the task workflow owner of a start point", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return record.HasTaskWorkflowImport(ctx, tx, w.records, point.Project, issue)
	})
	if err != nil || !owned {
		return err
	}
	if w.taskIssues == nil {
		return fmt.Errorf("cannot read the native task workflow of %s for start point %d", issue, point.ID)
	}
	return w.readAffectedTaskIssue(ctx, issue)
}

func (w *workflowRuntime) workflowCore(_ record.Store, engine *workflow.Engine) workflow.CoreEvents {
	adapter := workflowcore.New(w.records, engine)
	w.runner = workflowcore.Runner(w.pool, adapter).WithClock(engine)
	return workflowcore.NewEvents(w.runner, adapter)
}

func (w *workflowRuntime) repairOwnersAcceptances(ctx context.Context) error {
	id := "owners-acceptance-repair:" + w.dispatchProject
	if _, err := intake.ApplyFact(ctx, w.pool, "daemon", id, intake.OwnersAcceptanceRepair{}, w.handlers...); err != nil {
		return fmt.Errorf("repair the owners' acceptances of %s a release before left: %w", w.dispatchProject, err)
	}
	return nil
}
