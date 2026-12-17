package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// wakeOutbox is the records' wake (projectRecords.wake): it reaches the outbox attach stored, and
// nothing before attach.
func (w *workflowRuntime) wakeOutbox(issue string, kind record.OutboxKind) {
	if r := w.outboxWake.Load(); r != nil {
		r.wake(issue, kind)
	}
}

// enqueueOutbox writes outbox rows of issue, due now, in one transaction of its own, which owns
// the commit hook that write registers (projectRecords, pg.OnCommit) so each row's lane is
// woken as it commits — exactly as the re-hold of a notice does (reholdNotice). It is what
// supervision's update-round sweep and its stall backstop write their notices, their asks and
// their issue message through (plan.enqueue), and the narrowest thing that gives
// supervision an outbox at all: rows to write, and no engine, no admission and no Dispatch client
// behind it. Rows given together land together or not at all, so a stall is never half told.
//
// It answers whether it wrote them. Supervision builds its rows from a claim's issue with no
// record read, and a claim of another project's issue, which the operator's spawn makes under
// this daemon's token, is in its sweeps as every claim is: a row keyed by that issue is one only
// that project's daemon runs (claim.KeyOfProject). So for such an issue it writes nothing, logs
// nothing and answers false, and each caller says what it did instead; the store's refusal of
// such a key (projectRecords.ownsKey) is never reached from here.
func (w *workflowRuntime) enqueueOutbox(ctx context.Context, issue string, payloads ...record.OutboxPayload) (bool, error) {
	return w.enqueueOutboxRows(ctx, issue, "", payloads)
}

// enqueueOutboxOnce records the event and queues the notice in the same transaction.
// Another daemon using the same event ID cannot queue a second notice.
func (w *workflowRuntime) enqueueOutboxOnce(ctx context.Context, issue, eventID string, notice record.Notice) (bool, error) {
	return w.enqueueOutboxRows(ctx, issue, eventID, []record.OutboxPayload{notice})
}

// onceNotice is a row a caller decided, inside the transaction of enqueueOutboxOnceWith, to
// queue once: the event id that queues it once (processed_events), the further once-only ids the
// row covers (covers), each marked processed with it, so a later row under one of them is not
// queued, the row's payload (a notice, or the alert of a role held on another project's issue, which
// the caller queues under its own project's key), and the caller's own write, nil for none, which
// commits with the row and only with it.
type onceNotice struct {
	eventID string
	covers  []string
	payload record.OutboxPayload
	written func(ctx context.Context, tx pgx.Tx) error
}

// enqueueOutboxOnceWith runs decide in one transaction of its own, and queues on issue the row
// decide answers, once under its event id, then marks the ids it covers and runs its write, all in
// that same transaction: a caller whose row depends on what it reads and writes there (the teller
// of a held refresh, supervision.refreshHeld) decides and tells in one commit, so a restart or a
// second teller between its read and its telling tells nobody twice. decide answering nil queues
// nothing and commits what decide wrote. It answers whether it queued the row: not for an issue of
// another project, where decide does not run (enqueueOutbox), nor where the event was marked
// already, where neither the covered ids nor the write are.
func (w *workflowRuntime) enqueueOutboxOnceWith(ctx context.Context, issue string, decide func(context.Context, pgx.Tx) (*onceNotice, error)) (bool, error) {
	if !claim.KeyOfProject(w.dispatchProject, issue) {
		return false, nil
	}
	written := false
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		once, err := decide(ctx, tx)
		if err != nil || once == nil {
			return err
		}
		rows, err := newOutboxRows(issue, []record.OutboxPayload{once.payload})
		if err != nil {
			return err
		}
		if written, err = w.enqueueRowsIn(ctx, tx, issue, once.eventID, rows); err != nil || !written {
			return err
		}
		for _, covered := range once.covers {
			if _, err := w.records.MarkProcessed(ctx, tx, terminalSource, covered); err != nil {
				return fmt.Errorf("mark %s covered by %s on %s: %w", covered, once.eventID, issue, err)
			}
		}
		if once.written == nil {
			return nil
		}
		return once.written(ctx, tx)
	}); err != nil {
		return false, err
	}
	return written, nil
}

// processed answers whether eventID is marked in processed_events under terminalSource, read
// through tx: the mark enqueueOutboxOnceWith writes for a notice's event id and for each id it
// covers.
func (w *workflowRuntime) processed(ctx context.Context, tx pgx.Tx, eventID string) (bool, error) {
	return w.records.Processed(ctx, tx, terminalSource, eventID)
}

func (w *workflowRuntime) enqueueOutboxRows(ctx context.Context, issue, eventID string, payloads []record.OutboxPayload) (bool, error) {
	if !claim.KeyOfProject(w.dispatchProject, issue) {
		return false, nil
	}
	rows, err := newOutboxRows(issue, payloads)
	if err != nil {
		return false, err
	}
	written := false
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) (err error) {
		written, err = w.enqueueRowsIn(ctx, tx, issue, eventID, rows)
		return err
	}); err != nil {
		return false, err
	}
	return written, nil
}

// newOutboxRows is a row of issue, due now, for each of payloads.
func newOutboxRows(issue string, payloads []record.OutboxPayload) ([]record.OutboxRow, error) {
	rows := make([]record.OutboxRow, 0, len(payloads))
	for _, payload := range payloads {
		row, err := record.NewOutboxRow(issue, payload, time.Now().UTC())
		if err != nil {
			return nil, fmt.Errorf("enqueue a %s row of %s: %w", payload.OutboxKind(), issue, err)
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// enqueueRowsIn queues rows of issue in tx, under eventID once where it names one, and answers
// whether it queued them: not where that event was marked already.
func (w *workflowRuntime) enqueueRowsIn(ctx context.Context, tx pgx.Tx, issue, eventID string, rows []record.OutboxRow) (bool, error) {
	if eventID != "" {
		fresh, err := w.records.MarkProcessed(ctx, tx, terminalSource, eventID)
		if err != nil || !fresh {
			return false, err
		}
	}
	for _, row := range rows {
		if err := w.records.Enqueue(ctx, tx, row); err != nil {
			return false, fmt.Errorf("enqueue a %s row of %s: %w", row.Kind, issue, err)
		}
	}
	return true, nil
}

func (w *workflowRuntime) newOutbox(publisher outboxNotices, sup *supervisor, trees outboxTrees, steps []record.DesignStep, controllerLaunched bool) *outbox {
	runner := newOutbox(w.pool, w.records, w.dispatch, publisher, sup, trees, w.tokens, w.handlers,
		steps, w.projectID, w.dispatchProject, w.stateDir, w.githubAPI, w.repositories, w.acts, controllerLaunched, w.log)
	runner.putProjectController, runner.controllerP0 = w.putProjectController, w.controllerP0
	return runner
}

// attach gives the workflow what only supervision has: the outbox, built on its supervisor and
// its runtime, and the deployment's budget limits, which a failed claim's fact carries to the
// workflow engine (applyTerminal). The pace a paced catch-up's wake line names is the
// supervisor's own (supervise.WakePace, the rate and the burst the machines are held to), which
// the outbox reads through that supervisor where it writes the line (wakeRan); the pacer both
// lanes wait in — the workflow's catch-up through its catchUpPacing, the machines at their gate —
// was built before either of them (run). The outbox's merge-queue read uses this runtime's
// head-bound read and mergeability callback. Its conflict confirm follows an open newer head,
// prepares the whole answer, records a merged answer, or applies its mergeability
// (readPullRequest, followHead, readMergeabilityAnswer, applyMergeabilityAnswer). Both rows wait
// this runtime's wait before another attempt (mergeStateWait); a conflict confirm whose last
// attempt read no answer hands the head to this runtime's merge-state reader to follow
// (queueMergeStateFollow). The outbox's branch create runs the private-name rules boot compiled
// (privateNameRules). All are set before the records' wake can reach the outbox
// (outboxWake). Whether an issue still holds its workspace, which a repository kept for an
// unrecorded issue is answered while (keptRepository), is read from the runtime (workspaceHeldBy),
// and so is the rule the end of an issue's pod runs the rename pass under, the outbox's podEnded,
// which also drops that repository (podEndsOn). The outbox judges each queued merge-forward
// message by the deployment this runtime's running engine holds (workflow.Engine.Deployment),
// whichever daemon wrote the row; a runtime a test builds with no engine leaves the outbox the
// zero deployment.
func (w *workflowRuntime) attach(supervision *supervision) {
	w.log.Info("legion workflow boot stage", "stage", "outbox")
	w.outbox = w.newOutbox(supervision.plan.listener.publisher(supervision.cfg.EnvoyURL),
		supervision.supervisor, supervision.supervisor.store, supervision.cfg.Gates.Steps(),
		supervision.cfg.ControllerLaunch == config.ControllerLaunchDaemon)
	w.outbox.hold, w.outbox.beforeStartTask = supervision.plan.holdOutbox, supervision.plan.beforeStartTask
	w.outbox.laneCount = supervision.plan.outboxLaneCount
	w.outbox.beforeStatusWrite, w.outbox.failFinish = supervision.plan.beforeOutboxStatusWrite, supervision.plan.failOutboxFinish
	w.outbox.issueLocks = w.issueLocks
	w.dropConsumedEvent = supervision.plan.dropConsumedEvent
	w.outbox.readPullRequest, w.outbox.applyMergeability, w.outbox.mergeStateWait = w.readPullRequest, w.applyMergeability, w.mergeStateWait
	w.outbox.followHead = w.followHead
	w.outbox.readMergeabilityAnswer, w.outbox.applyMergeabilityAnswer = w.readMergeabilityAnswer, w.applyMergeabilityAnswer
	w.outbox.queueMergeStateFollow = w.queueMergeStateFollow
	w.outbox.readLinkedPullRequest, w.outbox.linkHead = w.readLinkedPullRequest, w.setLinkHead
	w.outbox.openPullRequestsOn, w.outbox.heardSpelling, w.outbox.streamAt = w.openPullRequestsOn, w.heardSpelling, w.streamAt
	w.outbox.privateNameRules = supervision.plan.privateNameRules
	w.outbox.gitOrigin = supervision.cfg.GitOrigin
	w.outbox.alerts = w.alerts
	w.outbox.podEnded = w.podEndsOn(supervision.supervisor.deps.Runtime)
	w.outbox.prepareHandover = w.prepareHandover
	w.outbox.sweepEvery = w.outboxSweep
	w.outbox.engine = w.engine
	if w.engine != nil {
		w.outbox.deployment = w.engine.Deployment()
		supervision.finalKept = w.engine.CountLateFinal
	}
	w.outbox.catchUps = w.catchUps
	w.outboxWake.Store(w.outbox)
	w.limits = supervision.supervisor.deps.Limits
	supervision.supervisor.OnDurableState(w.claimDurableState)
	supervision.applySweepFacts = w.applySweepFacts
	supervision.openRuns = w.openRuns
	if w.pauses != nil {
		// The flag is read again at each sweep, so a pause made or ended through a
		// daemon of an earlier release during an upgrade, which takes no project hold, reaches this
		// daemon's machines within one sweep.
		w.outbox.refreshPause = w.pauses.service.Refresh
	}
	w.attachIdleRelease(supervision)
	w.workspaceHeld = workspaceHeldBy(supervision.supervisor.deps.Runtime, w.stateDir)
}

// idleRelease is the deployment's idle release, and whether the deployment releases pods at all:
// `runtime: kubernetes` with a non-zero idle_minutes. The idle tick (attachIdleRelease) and the
// backstop a pause's stop arms (releaseBackstop) both read it.
func idleRelease(cfg config.Config) (config.IdleReleaseConfig, bool) {
	k := cfg.Runtime.Kubernetes
	if cfg.Runtime.Name != "kubernetes" || k == nil || !k.IdleRelease.Releases() {
		return config.IdleReleaseConfig{}, false
	}
	return k.IdleRelease, true
}

// attachIdleRelease wires the idle tick, and leaves it off unless the deployment releases pods
// (idleRelease), over a runtime that can say whether an issue's pod runs the image the
// configuration names and whether it still holds the issue's Sandbox (issuePods).
//
// The repository reading the rule's repository hold rests on is supervision's
// (podRepositoryDrifted), which reads the pod through the runtime and the record through the
// plan's own reader (plan.recordedRepository), set before supervision was built, so the hold is
// never left reading an issue whose record nothing can answer for.
//
// The idle view's record half — what the record holds of each claim's role, which the reminder
// hold asks of a claim that works the open phase (record.PhaseOwed) — is the workflow's record
// read in the view's own transaction (record.FillIdleClaims), handed to the store here since the
// store cannot import record (store.IdleRecords). The issue it reads is the one the view read,
// with its running steps (record.IssueStanding of its pods.StepStanding), so no read is added.
func (w *workflowRuntime) attachIdleRelease(supervision *supervision) {
	release, ok := idleRelease(supervision.cfg)
	if !ok {
		return
	}
	podRuntime, ok := supervision.supervisor.deps.Runtime.(issuePods)
	if !ok {
		w.log.Warn("idle release: the runtime reads no issue pod, so no pod is released")
		return
	}
	w.idlePeriod, w.idleStore, w.idleRuntime = release.Idle(), supervision.supervisor.store, podRuntime
	w.idleStore.ReadIdleRecordsWith(func(ctx context.Context, tx pgx.Tx, issue string, generation uint64, standing pods.StepStanding, claims []pods.IdleClaim) error {
		return record.FillIdleClaims(ctx, w.records, tx, issue, generation, standing, claims)
	})
	w.idleRepositoryDrifted = supervision.podRepositoryDrifted
	w.outbox.backstop = releaseBackstop(supervision.cfg)
	// The idle rule for a pod with no live claim runs, so it ends a start's wait for a pod built
	// before the start's role (outbox.idleReleases).
	w.outbox.idleReleases = true
}
