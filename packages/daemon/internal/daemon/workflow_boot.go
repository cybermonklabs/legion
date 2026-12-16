package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	coredaemon "github.com/sjawhar/legion/daemon/internal/core/daemon"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// recordBoot writes this boot's daemon_boot row and its marker (store.Store.RecordWorkflowBoot),
// and in the same transaction, before those rows, the boot's reset after an earlier release's boot
// (record.ResetGatesAfterEarlierRelease): where the project's newest
// earlier boot has no marker, an earlier release, or this release without the workflow, booted
// since this release's last boot with it, and the reset puts the design gates of the project's
// issues in version mode, ending no basis and telling nothing, and queues the gate seed of each
// registered step of each tree in the workflow, whose verdict then tells each change from the
// standing version mode reads. openWorkflow runs it before the boot's first write of a record and
// before any fact: the repository backfill, the publications and seeds queued after it, the open
// of the uncounted runs, the reconcile, the catch-up and the consumers all come after it, and so
// do the daemon's port, its supervision and the image probe. The boot and the reset commit
// together, so a boot that fails after this leaves its marked row, which it stamps as it returns
// (stampRecordedBoot), and the next boot resets nothing over rows this release wrote since; and
// run takes over the id written here (takeBoot) rather than recording a second row. A boot that
// cannot write it fails, as the publications after it do. From here the engine holds every merge
// in merging, every close of an issue in verifying and the opening of its production checks until
// this boot's fact is applied (workflow.Engine.AwaitBoot), since that fact is applied beside the
// consumers and every fact of the boot comes after this.
func (w *workflowRuntime) recordBoot(ctx context.Context, st *store.Store) error {
	var reset record.GateReset
	startedAt := time.Now().UTC()
	id, err := st.RecordWorkflowBoot(ctx, w.dispatchProject, startedAt, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		reset, err = record.ResetGatesAfterEarlierRelease(ctx, tx, w.records, w.dispatchProject, w.gatedSteps, startedAt)
		return err
	})
	if err != nil {
		return err
	}
	w.bootRecord, w.bootStore, w.bootStarted = id, st, startedAt
	if err := st.SetBootRelease(ctx, id, w.release); err != nil {
		return err
	}
	w.engine.AwaitBoot(w.bootFact(id))
	if reset.EarlierBoot != 0 {
		w.log.Info("legion workflow boot found that an earlier release, or this release without the workflow, booted since this release's last boot with it, and put the project's design gates in version mode",
			"earlierBoot", reset.EarlierBoot, "boot", id, "rowsReset", reset.Rows, "gateSeeds", reset.Seeds)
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
// for that connection has replayAcquire of its own (store.BoundAfterAcquire). A budget counted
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
	read, cancel := store.BoundAfterAcquire(ctx, replayAcquire, budget)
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
		fact, cancel := store.BoundAfterAcquire(ctx, replayAcquire, budget)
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
		return w.repairOwnersAcceptances(ctx)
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
// the workflow applies before it sweeps (dispatch://INFRA-5910 decision 9): the read is made once
// the boot's other stages are done and before the fact is applied (applyBoot), and a boot that
// retries reads again. Before the fact the workflow core is told of the restart (restartCore) and
// swept (sweepCore), which fires each deadline and obligation point that fell due while the daemon
// was down.
func (w *workflowRuntime) booted(ctx context.Context, bootID int64) error {
	fact := intake.DaemonBooted{Boot: bootID, Links: w.readLinksAtBoot(ctx)}
	_, eventID := w.bootFact(bootID)
	if err := w.restartCore(ctx, eventID); err != nil {
		return fmt.Errorf("restart the workflow core of %s: %w", w.dispatchProject, err)
	}
	w.sweepCore(ctx)
	return w.applyBoot(ctx, fact)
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
	w.openCoreTimer()
	return nil
}

// openCoreTimer lets the core's timer arm (wakeAtCorePoints) once this boot's fact is applied, after
// the boot sweep delivered what fell due while the daemon was down. A runtime with no timer, a test's,
// has nothing to open.
func (w *workflowRuntime) openCoreTimer() {
	if w.coreBooted != nil {
		w.coreBootedOnce.Do(func() { close(w.coreBooted) })
	}
}

// bootFact is the source and the event id the fact of boot bootID is applied under (booted), the
// fact the engine's merges wait for from recordBoot on.
func (w *workflowRuntime) bootFact(bootID int64) (source, eventID string) {
	return "daemon", fmt.Sprintf("boot:%s:%d", w.dispatchProject, bootID)
}

// applyCore applies e to the workflow core's state of issue under key, under the fact lock every
// writer of the workflow's tables takes: the core's apply settles the engine's fact.
func (w *workflowRuntime) applyCore(ctx context.Context, issue, key string, e coreworkflow.Event) error {
	return store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := intake.SerializeFacts(ctx, tx); err != nil {
			return err
		}
		_, err := w.runner.Apply(ctx, issue, key, coredaemon.WorkflowCoreEvent(issue, e))
		return err
	})
}

// owedTaskDelivered tells the workflow core that the task its effect id owed reached its claim
// (the outbox's start) at at, the moment the outbox saw it delivered, which ends the core's wait for
// it. at is the event's source time, which the core's runner stores beside its runner time.
func (w *workflowRuntime) owedTaskDelivered(ctx context.Context, issue string, id core.EffectID, at time.Time) error {
	return w.applyCore(ctx, issue, workflowcore.DeliveredKey(id), coreworkflow.NewDelivered(workflowcore.TimeOf(at), id))
}

// restartCore tells the workflow core's state of each issue the runner holds, which are this
// project's (wireCore), that the runner started again, under key, the boot's, at the boot's start
// (bootStarted), the restart's source time. The restart changes no state, so an issue whose apply
// fails is logged and holds up neither the other issues nor the boot.
func (w *workflowRuntime) restartCore(ctx context.Context, key string) error {
	subjects, err := w.runner.Subjects(ctx)
	if err != nil {
		return err
	}
	started := workflowcore.TimeOf(w.bootStarted)
	for _, issue := range subjects {
		if err := w.applyCore(ctx, issue, key, coreworkflow.NewRestart(started)); err != nil {
			w.log.Error("apply the workflow core's restart to an issue", "issue", issue, "error", err)
		}
	}
	return nil
}

// wireCore gives the runtime the workflow core as the daemon runs it: the adapter over the runtime's
// records and engine, the core timer's channels (coreRearm, coreBooted), the core's runner on the
// daemon's clock, the engine's, owning the issues of this daemon's project alone (ownsCoreSubject)
// and re-arming the timer after each apply (rearmCore), and the engine's door to that runner
// (UseCoreEvents). openWorkflow wires it once the engine stands, and so does every runtime a test
// builds by hand that boots, sweeps or delivers an owed start: the core is never absent where the
// daemon has one.
func (w *workflowRuntime) wireCore() {
	adapter := workflowcore.New(w.records, w.engine)
	w.coreRearm, w.coreBooted = make(chan struct{}, 1), make(chan struct{})
	w.runner = workflowcore.Runner(w.pool, adapter).WithClock(w.engine).Owning(w.ownsCoreSubject).OnApplied(w.rearmCore)
	w.engine.UseCoreEvents(workflowcore.NewEvents(w.runner, adapter))
}

// ownsCoreSubject says whether subject, a subject of the workflow core's runner, is an issue of this
// daemon's project (claim.KeyOfProject). Every project's daemon on the database shares the runner's
// tables, and each restarts and sweeps only its own issues: the core loads an issue from the
// daemon's records, which hold no other project's.
func (w *workflowRuntime) ownsCoreSubject(subject string) bool {
	return claim.KeyOfProject(w.dispatchProject, subject)
}

// sweepCore delivers what is due of this project's issues in the workflow core's runner
// (corerun.Runner.Sweep, wireCore): its kept deadlines and the work, controller and outage points
// of its obligations, which fire nowhere else. The boot sweeps after its restart (booted), the
// entry sweep's tick sweeps every period after (tickEntrySweep), and the core's timer sweeps at each
// due time between (wakeAtCorePoints), which each sweep re-arms. A sweep that fails is logged, and
// holds up neither the boot nor the tick: what it did not deliver stays kept, and the next sweep
// delivers it.
func (w *workflowRuntime) sweepCore(ctx context.Context) {
	if _, err := w.runner.Sweep(ctx); err != nil && ctx.Err() == nil {
		w.log.Warn("sweep the workflow core's due deadlines and obligation points failed", "error", err)
	}
	w.rearmCore()
}

// rearmCore asks the core's timer to read the next due time again (wakeAtCorePoints): after each
// apply of the core's runner commits (wireCore's OnApplied) and after each sweep. It never
// blocks, and in a runtime with no timer it does nothing.
func (w *workflowRuntime) rearmCore() {
	select {
	case w.coreRearm <- struct{}{}:
	default:
	}
}

// coreTimerRetry is the least wait the core's timer takes after a timer's sweep that delivered
// nothing, by failing or finding nothing due: the runner's allowance (coredaemon.DefaultLimits'
// Runner, r). A point due and not deliverable is retried at that pace, not in a loop.
const coreTimerRetry = 10 * time.Second

// coreTimerRunner is what wakeAtCorePoints asks of the workflow core's runner. A test substitutes
// one whose next due time it sets.
type coreTimerRunner interface {
	NextDue(ctx context.Context) (time.Duration, bool, error)
	Sweep(ctx context.Context) (int, error)
}

// wakeAtCorePoints holds the daemon's one timer for the workflow core until ctx ends, armed for the
// earliest kept deadline or obligation point of this project's issues (corerun.Runner.NextDue), so
// each is delivered at its due time and not up to a tick late: the composed step's deadline_met
// assumes a point is delivered within the runner's allowance r, ten seconds, and the outage point
// falls r before the deadline. It reads the next due time again at each re-arm (rearmCore): after
// each apply commits, which can keep an earlier one, and after each sweep, the boot's included. At
// the due time it sweeps. The entry sweep's tick still sweeps every period, as the fallback. It arms
// first once this boot's fact is applied (openCoreTimer): what fell due while the daemon was down is
// the boot sweep's to deliver, before that fact (booted).
func (w *workflowRuntime) wakeAtCorePoints(ctx context.Context) {
	w.wakeAtCorePointsOf(ctx, w.runner)
}

func (w *workflowRuntime) wakeAtCorePointsOf(ctx context.Context, runner coreTimerRunner) {
	if w.coreBooted != nil {
		select {
		case <-ctx.Done():
			return
		case <-w.coreBooted:
		}
	}
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	var floor time.Duration
	for {
		timer.Stop()
		if next, ok, err := runner.NextDue(ctx); err != nil {
			if ctx.Err() == nil {
				w.log.Warn("read the workflow core's next due time failed; the entry sweep's tick sweeps it", "error", err)
			}
		} else if ok {
			timer.Reset(max(next, floor))
		}
		select {
		case <-ctx.Done():
			return
		case <-w.coreRearm:
			floor = 0
		case <-timer.C:
			delivered, err := runner.Sweep(ctx)
			if err != nil && ctx.Err() == nil {
				w.log.Warn("sweep the workflow core's due deadlines and obligation points failed", "error", err)
			}
			floor = 0
			if err != nil || delivered == 0 {
				floor = coreTimerRetry
			}
		}
	}
}

// repairOwnersAcceptances applies the repair of the acceptances a release before this one left
// with no owner at work (intake.OwnersAcceptanceRepair, workflow's ownersAcceptanceRepair): a run
// that release started under the architect above the issue, and an owner it left failed with no
// start queued. It runs after the boot fact, so it reads the runs and claims that fact settled.
// Like repairCutoverMergers it is applied under the one event id the project keeps for it, so
// processed_events records that it ran and a later boot's apply is a duplicate that repairs
// nothing: a boot replays nothing it does not owe (Main's decision, INFRA-3570).
func (w *workflowRuntime) repairOwnersAcceptances(ctx context.Context) error {
	id := "owners-acceptance-repair:" + w.dispatchProject
	if _, err := intake.ApplyFact(ctx, w.pool, "daemon", id, intake.OwnersAcceptanceRepair{}, w.handlers...); err != nil {
		return fmt.Errorf("repair the owners' acceptances of %s a release before left: %w", w.dispatchProject, err)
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
// first. It queues nothing, and a boot that runs again opens nothing; it logs how many runs it
// opened when it opened any, once its transaction has committed. It logs too, at every boot and
// zero included, how many issues stand on a sign-off the backfill could not prove
// (record.Store.UnprovedSignOffs); the start each owes is named when it is written with no mark.
func (w *workflowRuntime) openUncountedRuns(ctx context.Context) error {
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := intake.SerializeFacts(ctx, tx); err != nil {
			return fmt.Errorf("serialize the open of the uncounted runs with every fact: %w", err)
		}
		opened, err := w.engine.OpenUncountedRuns(ctx, tx)
		if err != nil {
			return err
		}
		if opened != 0 {
			store.OnCommit(ctx, func() { w.log.Info("opened the runs a start of an earlier release began", "count", opened) })
		}
		unproved, err := w.records.UnprovedSignOffs(ctx, tx, w.dispatchProject)
		if err != nil {
			return err
		}
		store.OnCommit(ctx, func() { w.log.Info(unprovedSignOffsLine, "count", unproved) })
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
// It runs only at a boot after a release change (Main's decision, INFRA-3570: a boot replays
// nothing it does not owe): the shape it repairs arises only where a release rolls forward after a
// rollback. So where the project's newest boot before this one (store.PreviousBootRelease) ran this
// same release, it reads nothing and logs that it skipped; it runs where that release differs, is
// not known (a boot before the release was recorded, or none), or where this build names no
// release.
func (w *workflowRuntime) repairOpenChecks(ctx context.Context) error {
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := intake.SerializeFacts(ctx, tx); err != nil {
			return fmt.Errorf("serialize the repair of the open production checks with every fact: %w", err)
		}
		before, known, err := store.PreviousBootRelease(ctx, tx, w.dispatchProject, w.bootRecord)
		if err != nil {
			return err
		}
		if known && w.release != "" && before == w.release {
			store.OnCommit(ctx, func() {
				w.log.Info("the boot ran the release the project's last boot ran, so it repaired no open production check", "release", w.release)
			})
			return nil
		}
		looks, generations, err := w.engine.RepairOpenChecks(ctx, tx)
		if err != nil {
			return err
		}
		if looks != 0 || generations != 0 {
			store.OnCommit(ctx, func() {
				w.log.Info("gave open production check looks a look id and a new task, and open checks the generation they opened at",
					"looks", looks, "generations", generations)
			})
		}
		return nil
	}); err != nil {
		return fmt.Errorf("repair the open production checks of %s: %w", w.dispatchProject, err)
	}
	return nil
}
