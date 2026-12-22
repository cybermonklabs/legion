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
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// recordBoot writes this boot's daemon_boot row and its marker (store.Store.RecordWorkflowBoot),
// and in the same transaction, before those rows, the boot's reset after an earlier release's boot
// (record.ResetGatesAfterEarlierRelease): where the project's newest
// earlier boot has no marker, an earlier release, or this release without the workflow, booted
// since this release's last boot with it, and the reset puts the design gates of the project's
// issues in version mode, ending no basis and telling nothing, and queues the gate seed of each
// registered step of each tree in the workflow, whose verdict then tells each change from the
// standing version mode reads. The same transaction queues the boot event of run, with settings
// and the schema version the store records now that this boot's migrations ran, and after it the
// designGate changes of the steps the reset moved (queueStateBoot), so each move commits with the
// row it moved. openWorkflow runs it before the boot's first write of a record and before any
// fact: the repository backfill, the publications and seeds queued after it, the open of the
// uncounted runs, the reconcile, the catch-up and the consumers all come after it, and so do the
// daemon's port, its supervision and the image probe. The boot and the reset commit together, so a
// boot that fails after this leaves its marked row, which it stamps as it returns
// (stampRecordedBoot), and its boot event, and the next boot resets nothing over rows this release
// wrote since; and run takes over the id written here (takeBoot) rather than recording a second
// row. A boot that cannot write it fails, as the publications after it do. From here the engine
// holds every merge in merging, every close of an issue in verifying and the opening of its
// production checks until this boot's fact is applied (workflow.Engine.AwaitBoot), since that fact
// is applied beside the consumers and every fact of the boot comes after this.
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

// takeBoot hands run this boot's daemon_boot row (recordBoot) once nothing between the record and
// the daemon's own stop returns: run stamps the row at that stop, so the runtime no longer does.
func (w *workflowRuntime) takeBoot() int64 {
	id := w.bootRecord
	w.bootRecord = 0
	return id
}

// stampRecordedBoot stamps the end of this boot's daemon_boot row (stampBoot) while the runtime
// still answers for it: a boot that returns after recordBoot and before run took the row over
// (takeBoot), whether a step of openWorkflow after the record, its port, its supervision, the
// image probe or its readiness probes refused it or a stop ended it there. It stamps the row once,
// and logs a stamp the store refuses, since the boot is returning already.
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

// gatewayClassBootLine is the one line the boot's step of the gateway-class mark writes
// (queueGatewayClassBoot), with the number of rows it queued.
const gatewayClassBootLine = "legion workflow boot queued a gateway-class write for each Sandbox whose mark differs from its target's"

// queueGatewayClassBoot is the boot's scan of the gateway-class marks, which run takes once the
// boot's listing has applied (reconcile) and before the roots' catch-up, the boot's id already told
// and the lane already running (startGatewayClassLane). It asks marks for each Sandbox of the
// project whose mark differs from what its target wants, with the uid it read, against the records
// the listing left, so a Sandbox of an issue the listing records first is read against that
// record. It then queues one gateway_class row for each difference in one transaction
// (enqueueGatewayClass), and raises no record's counter, since each row raises it when it runs
// (RaiseGatewayClass), and it logs one line with their count. A read or a queue that fails is its
// error, and run tries the step again as it tries its other boot probes.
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

// enqueueGatewayClass queues one gateway_class row for each of targets, due now and keyed so the
// project's own outbox runs it (gatewayClassRow), in one transaction of its own, through the
// workflow's records (projectRecords), whose commit hook wakes each row's lane once the transaction
// commits. It is the queue of the boot's rows (queueGatewayClassBoot) and of the launch's word of a
// mark it could not write (launchMarks). No target queues nothing and opens no transaction.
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

// startGatewayClassLane tells marks the id of this boot, the one recordBoot recorded and takeBoot
// hands run later, which every write of the controller's mark carries from then on
// (SetGatewayClassBoot), and starts the boot's own outbox runner of the gateway-class lane alone.
// run calls it before the boot's listing (reconcile): that is the runtime's first word of the
// boot's id, before supervision launches anything, since the controller's launch is supervision's
// start, after attach. So a change of a record that the listing commits, each event its catch-up of
// an own write applies on its own among them, or that the roots' catch-up or a later fact commits,
// reaches its pod within 30 seconds of its commit however long the rest of the listing or the
// catch-up runs, the boot's scan of the marks (queueGatewayClassBoot) queuing its rows after the
// listing. It sweeps at once and every outboxSweep, as the outbox attach builds does, and the
// records' wake of a row of its lane reaches it (wakeOutbox). That outbox leaves the lane to it
// (attach), so each lane has one runner, and no row of another kind runs before attach. Its rows
// write through marks and start no turn, so it needs no supervisor. It runs until ctx ends or stop
// ends it, and stop waits for it to return, the row it runs settled first (Run). A boot id marks
// refuses is its error, and starts no runner.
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

// replayTerminal applies the ready or failure fact of every stored claim in either state that no
// daemon applied: one whose live apply (terminal) failed, or whose fact a daemon's stop cut off
// after the claim's state was written. Nearly all were applied when they happened, and ApplyFact
// would take the fact lock only to find so, so the replay reads which are applied in one query
// (intake.Applied) and applies only the rest, one at a time as every fact applies.
//
// The read and each fact get budget of their own, on ctx, the daemon's lifetime, rather than one
// budget shared by the whole replay. A fact may wait its turn on the lock behind a live one (a
// restored claim's failure, a daemon of another project on the same database), so a replay of
// hundreds of facts takes as long as they take, and the boot never exits on their count; a
// Postgres that never answers still ends the boot within one wait for a connection and one budget
// (below), and the daemon's stop ends the replay. supervision.start runs it before any hello is
// admitted.
//
// Each budget counts from the moment its transaction holds a connection of the pool, and the wait
// for that connection has replayAcquire of its own (pg.BoundAfterAcquire). A budget counted
// before that wait would also bound the pool queue: live failures of restored claims apply beside
// the replay on connections of their own, so the replay could spend its budget waiting for one of
// the pool's few connections before its read began.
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

// replayAcquire is how long each read and fact of the boot's terminal replay waits for a
// connection of the pool before its budget starts (replayTerminal). The pool turns over as each
// transaction ends, so thirty seconds is a queue many writes deep, against writes of milliseconds;
// a Postgres that gives no connection at all still ends the boot within it and the budget.
const replayAcquire = 30 * time.Second

// Each retry of the boot fact waits twice the last, from bootRetryFirst to at most bootRetryMax.
const (
	bootRetryFirst = time.Second
	bootRetryMax   = 30 * time.Second
)

// runBooted applies this boot's fact (booted), then the repair of the owners' acceptances a
// release before left (repairOwnersAcceptances), beside the serving API, retrying every failure — a
// timeout included — on a backoff, each logged at ERROR, until both land or the daemon stops. The
// fact is keyed by the boot and the repair by the project, so a retry after a commit whose answer
// was lost is a duplicate, not a second census or repair. Only the daemon's stop leaves them
// unapplied: the next boot applies its own fact, and the repair if no boot applied it yet.
func (w *workflowRuntime) runBooted(ctx context.Context, bootID int64) {
	retryUntilApplied(ctx, w.log, bootRetryFirst, bootRetryMax, func(ctx context.Context) error {
		if err := w.booted(ctx, bootID); err != nil {
			return err
		}
		if err := w.repairOwnersAcceptances(ctx); err != nil {
			return err
		}
		return w.reissueOpenAcceptances(ctx)
	})
}

// retryUntilApplied runs apply until it succeeds or ctx ends, waiting first, then twice as long up
// to most, between attempts, and logging each failure at ERROR. A failure once ctx has ended is the
// stop, and logs nothing.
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

// booted tells the workflow of this boot (intake.DaemonBooted), once every stored claim has its
// machine and the terminal facts are replayed: it starts, through the outbox's start, every claim
// that owns its issue's current phase and that the daemon or its own exit suspended. The fact
// carries what the boot read of the pull requests each running issue links (readLinksAtBoot), which
// the workflow applies before it sweeps: the read is made once
// the boot's other stages are done and before the fact is applied (applyBoot), and a boot that
// retries reads again. Each obligation point that fell due while the daemon was down is a
// core_point row the outbox's first sweep runs, once the outbox starts (run).
func (w *workflowRuntime) booted(ctx context.Context, bootID int64) error {
	return w.applyBoot(ctx, intake.DaemonBooted{Boot: bootID, Links: w.readLinksAtBoot(ctx)})
}

// applyBoot applies fact, the boot's, under the boot's event id (bootFact). A pull request a
// review kept for it holds back (intake.KeptReviewHold: the review's read failed, or a review was
// still kept after the last of the recorder's attempts) does not hold back the boot: the fact is
// applied again at once without that pull request's read (intake.BootWithout), which leaves it
// unrecorded with
// its facts kept, its link read queued by the boot. Each run leaves out one more read, so the boot
// applies at most once more than it has reads.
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
		// The pull requests whose reads the boot applied are recorded now, and the decoder's index
		// holds their links (linksTaken), so each takes the head branch and the repository GitHub
		// showed. One the boot left out takes them from the link read that records it.
		for _, read := range fact.Links.Reads {
			if read.Branch != "" {
				w.setLinkHead(read.Repo, read.Number, read.BaseRepo, read.Branch)
			}
		}
	}
	return nil
}

// bootFact is the source and the event id the fact of boot bootID is applied under (booted), the
// fact the engine's merges wait for from recordBoot on.
func (w *workflowRuntime) bootFact(bootID int64) (source, eventID string) {
	return "daemon", fmt.Sprintf("boot:%s:%d", w.dispatchProject, bootID)
}

// owedTaskDelivered tells the workflow core that the task its effect id owed reached its claim
// (the outbox's start) at at, the moment the outbox saw it delivered, which ends the core's wait for
// it. at is the event's source time, which the core's runner stores beside its runner time. The
// runner's Apply opens the transaction, takes the fact lock and waits its turn among the composed
// facts, as the core-point lane's DeliverPoint does.
func (w *workflowRuntime) owedTaskDelivered(ctx context.Context, issue string, id core.EffectID, at time.Time) error {
	e := coreworkflow.NewDelivered(workflowcore.TimeOf(at), id)
	_, err := w.runner.Apply(ctx, issue, workflowcore.DeliveredKey(id), coredaemon.WorkflowCoreEvent(issue, e))
	return err
}

// deliverCorePoint applies, in the workflow core's runner, the point a core_point row of issue
// carries (record.CorePoint), once the outbox's core-point lane runs it at the point's time
// (corerun.Runner.DeliverPoint): the point's event under the key point:<project>:<id>, which a
// second run of the row, after a lease that lapsed mid-apply, answers as a repeat. A point whose
// obligation has ended applies nothing, and its row finishes; a point the runner's time has not
// reached is an error, and its row runs again on the outbox's backoff.
//
// A point of an issue the core holds and steps no event of (corerun.ErrPointHeld: an issue held for
// its plan's unrecorded needs, record.HoldPlanSinks) is a wait, not a failure: the point
// applies once the hold ends, and nothing of the daemon repairs it before then, so the row waits on
// its backoff and the outbox logs it as a wait rather than ERROR on every attempt (wait.ErrWaiting,
// the outbox's settle).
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

// workflowCore is the workflow core as the daemon runs it over engine, which workflow.New builds it
// with (workflow.CoreDoor): the adapter over the runtime's records and engine's writes, the core's
// runner over the runtime's pool on the daemon's clock, the engine's, under the runtime's limits
// (coreLimits, the default ones where it holds none) (w.runner, which the outbox's doors and the
// boot apply through too), and the engine's door to that runner. The runtime's records are the
// store openWorkflow gives the engine (composeWorkflow), so the store New passes is not read
// again.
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

// repairOwnersAcceptances applies the repair of the acceptances a release before this one left
// with no owner at work (intake.OwnersAcceptanceRepair, workflow's ownersAcceptanceRepair): a run
// that release started under the architect above the issue, and an owner it left failed with no
// start queued. It runs after the boot fact, so it reads the runs and claims that fact settled.
// Like repairCutoverMergers it is applied under the one event id the project keeps for it, so
// processed_events records that it ran and a later boot's apply is a duplicate that repairs
// nothing: a boot replays nothing it does not owe.
func (w *workflowRuntime) repairOwnersAcceptances(ctx context.Context) error {
	id := "owners-acceptance-repair:" + w.dispatchProject
	if _, err := intake.ApplyFact(ctx, w.pool, "daemon", id, intake.OwnersAcceptanceRepair{}, w.handlers...); err != nil {
		return fmt.Errorf("repair the owners' acceptances of %s a release before left: %w", w.dispatchProject, err)
	}
	return nil
}

// The schema is shared by projects that upgrade independently. Only this project's new daemon
// can make its existing acceptances require the plugin that sends a read commit.
func (w *workflowRuntime) reissueOpenAcceptances(ctx context.Context) error {
	id := "owner-sign-off-upgrade:" + w.dispatchProject
	if _, err := intake.ApplyFact(ctx, w.pool, "daemon", id, intake.OwnerSignOffUpgrade{}, w.handlers...); err != nil {
		return fmt.Errorf("reissue open acceptances in %s for sign-off at a commit: %w", w.dispatchProject, err)
	}
	return nil
}

// repairCutoverMergers applies the boot's one-time repair of the mergers the `awaiting_merge`
// cutover left stopped (intake.CutoverMergerRepair, workflow's cutoverMergerRepair), under the
// one event id the project keeps for it, so processed_events records that it ran and a later
// boot's apply is a duplicate that repairs nothing. run applies
// it after the listing's reconcile and the roots' catch-up and before the consumers start, so no
// wake of the boot comes before it. A duplicate runs no handler, and the boot still writes its one
// record of the repair, so this logs it: the repair owed a start to no merger.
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

// openUncountedRuns gives each run no start of this release counted, which an issue of the
// project stands in at the boot, an open row in step_starts (workflow's OpenUncountedRuns), in one
// transaction of its own under the lock every fact applies under. run runs it before the listing's
// reconcile, the boot's first admission pass, and before any fact, so each fact's settle ends such
// a run as an open run, and a fact its agent's request applies waits for that agent's stream
// first. A boot that runs again opens nothing; it logs how many runs it opened when it opened any,
// once its transaction has committed. It logs too, at every boot and zero included, how many
// issues stand on a sign-off the backfill could not prove (record.Store.UnprovedSignOffs); the
// start each owes is named when it is written with no mark. In the same transaction it queues the
// write onto Dispatch of each attestation of an open run that no queued row writes
// (record.Store.QueueOpenAttestations), so an attestation an earlier release wrote reaches
// Dispatch without its step running again, and logs how many when it queued any.
func (w *workflowRuntime) openUncountedRuns(ctx context.Context) error {
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := intake.SerializeFacts(ctx, tx); err != nil {
			return fmt.Errorf("serialize the open of the uncounted runs with every fact: %w", err)
		}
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

// unprovedSignOffsLine is the boot's count of the issues that stand on a sign-off an earlier
// release made that the backfill could prove neither owed nor used: the merger's start each owes
// gets no sign-off mark, while a waiting message or a charged death still puts it first.
const unprovedSignOffsLine = "sign-offs an earlier release made that the records prove neither owed nor used; the merger's start each owes receives no sign-off mark"

// repairOpenChecks runs the boot's pass over the project's open production checks
// (workflow.Engine.RepairOpenChecks) in one transaction of its own under the lock every fact
// applies under. run runs it beside openUncountedRuns, before the listing's reconcile, the boot's
// first admission pass, and before any fact, so no leave the reconcile applies from the listing,
// no re-entry and no start row of this boot reads a check before it. It closes no check; it logs
// how many looks it gave an id and how many checks it gave a generation when it gave any, once
// its transaction has committed, and never a look id or a task.
//
// It runs only at a boot after a release change (a boot replays nothing it does not owe): the
// shape it repairs arises only where a release rolls forward after a
// rollback. So where the project's newest boot before this one (store.PreviousBootRelease) ran this
// same release, it reads nothing and logs that it skipped; it runs where that release differs, is
// not known (a boot before the release was recorded, or none), or where this build names no
// release. Either way it writes this boot's release in its own transaction
// (store.RecordBootRelease), so a boot carries its release only once this pass committed, and a
// first boot of a release that stopped before it leaves the repair to the next boot.
func (w *workflowRuntime) repairOpenChecks(ctx context.Context) error {
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := intake.SerializeFacts(ctx, tx); err != nil {
			return fmt.Errorf("serialize the repair of the open production checks with every fact: %w", err)
		}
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
