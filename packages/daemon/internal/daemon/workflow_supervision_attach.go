package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func (w *workflowRuntime) wakeOutbox(issue string, kind record.OutboxKind) {
	if r := w.gatewayClassLane.Load(); r != nil && record.LaneOf(kind) == record.LaneGatewayClass {
		r.wake(issue, kind)
		return
	}
	if r := w.outboxWake.Load(); r != nil {
		r.wake(issue, kind)
	}
}

func (w *workflowRuntime) enqueueOutbox(ctx context.Context, issue string, payloads ...record.OutboxPayload) (bool, error) {
	if !claim.KeyOfProject(w.dispatchProject, issue) {
		return false, nil
	}
	rows := make([]record.OutboxRow, 0, len(payloads))
	for _, payload := range payloads {
		row, err := record.NewOutboxRow(issue, payload, time.Now().UTC())
		if err != nil {
			return false, fmt.Errorf("enqueue a %s row of %s: %w", payload.OutboxKind(), issue, err)
		}
		rows = append(rows, row)
	}
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, row := range rows {
			if err := w.records.Enqueue(ctx, tx, row); err != nil {
				return fmt.Errorf("enqueue a %s row of %s: %w", row.Kind, issue, err)
			}
		}
		return nil
	}); err != nil {
		return false, err
	}
	return true, nil
}

func (w *workflowRuntime) newOutbox(publisher outboxNotices, sup *supervisor, trees outboxTrees, steps []record.DesignStep, controllerLaunched bool) *outbox {
	runner := newOutbox(w.pool, w.records, w.dispatch, publisher, sup, trees, w.tokens, w.handlers, w.owedTaskDelivered, w.deliverCorePoint, w.clockNow,
		steps, w.projectID, w.dispatchProject, w.stateDir, w.githubAPI, w.repositories, w.acts, controllerLaunched, w.log)
	runner.closeReadClock = w.clockNow
	if w.taskIssues != nil {
		runner.readAffectedIssue = w.readAffectedTaskIssue
		runner.releaseOutsideForTeam = w.releaseExecutingTeamTasks
	}
	runner.putProjectController, runner.controllerP0 = w.putProjectController, w.controllerP0
	runner.requestClose = w.requestClose
	if w.stateRun != "" {
		runner.queueWorkerEvent = w.queueWorkerEvent
	}
	return runner
}

func (w *workflowRuntime) attach(supervision *supervision) {
	if pods, ok := supervision.runtime.(interface {
		VirtualWorkspaceOf(runtime.Locator) (bool, error)
	}); ok {
		w.virtualWorkspaceOf = pods.VirtualWorkspaceOf
	}
	w.log.Info("legion workflow boot stage", "stage", "outbox")
	publisher := supervision.plan.listener.publisher(supervision.cfg.EnvoyURL)
	w.outbox = w.newOutbox(publisher,
		supervision.supervisor, supervision.supervisor.store, supervision.cfg.Gates.Steps(),
		supervision.cfg.ControllerLaunch == config.ControllerLaunchDaemon)
	w.outbox.reportSender = publisher.Send
	w.outbox.hold, w.outbox.beforeStartTask = supervision.plan.holdOutbox, supervision.plan.beforeStartTask
	w.completeReport = api.NewReportCompleter(api.Options{
		Pool: w.pool, Record: w.records, Handlers: w.handlers,
		Project: w.projectID, Completions: w.runner,
		Tokens: w.apps, GitHubAPI: w.githubAPI, StreamPoint: w.streamAt, Log: w.log,
		Stopping:          supervision.stopping,
		RepositoryRenames: supervision.cfg.RepositoryRenames, Serving: w.repositories.serving,
		HandoffCompleted: w.handoffCompleted, WorkingCopyArg: w.engine.WorkingCopyArg,
	})
	w.outbox.readRunReport = w.readRunReport
	w.outbox.prepareReport = w.prepareReport
	w.outbox.laneCount = supervision.plan.outboxLaneCount
	w.outbox.coreClock = supervision.plan.clock
	w.outbox.beforeStatusWrite, w.outbox.failFinish = supervision.plan.beforeOutboxStatusWrite, supervision.plan.failOutboxFinish
	w.outbox.issueLocks = w.issueLocks
	w.dropConsumedEvent = supervision.plan.dropConsumedEvent
	w.outbox.readPullRequest, w.outbox.applyMergeability, w.outbox.mergeStateWait = w.readPullRequest, w.applyMergeability, w.mergeStateWait
	w.outbox.followHead = w.followHead
	w.outbox.readMergeabilityAnswer, w.outbox.applyMergeabilityAnswer = w.readMergeabilityAnswer, w.applyMergeabilityAnswer
	w.outbox.queueMergeStateFollow = w.queueMergeStateFollow
	w.outbox.release, w.releaseMark = supervision.plan.release, supervision.plan.release
	w.releaseStopped = supervision.releaseStopped
	w.outbox.releaseStopped = w.releaseStopped
	w.outbox.readLinkedPullRequest, w.outbox.linkHead = w.readLinkedPullRequest, w.setLinkHead
	w.outbox.openPullRequestsOn, w.outbox.heardSpelling, w.outbox.streamAt = w.openPullRequestsOn, w.heardSpelling, w.streamAt
	w.outbox.gitOrigin = supervision.cfg.GitOrigin
	w.outbox.alerts = w.alerts
	w.outbox.podEnded = w.podEndsOn(supervision.supervisor.deps.Runtime)
	w.outbox.prepareHandover = w.prepareHandover
	w.outbox.sweepEvery = w.outboxSweep
	w.outbox.engine = w.engine
	if w.engine != nil {
		supervision.finalKept = w.engine.CountLateFinal
		supervision.olderPluginTasks = w.olderPluginTasks
	}
	w.outbox.catchUps = w.catchUps
	if w.gatewayClassLane.Load() != nil {
		w.outbox.runs = func(lane record.OutboxLane) bool { return lane != record.LaneGatewayClass }
	}
	w.outboxWake.Store(w.outbox)
	w.limits = supervision.supervisor.deps.Limits
	supervision.supervisor.deps.RefreshHeld = w.noticeHeldRefresh
	supervision.supervisor.OnDurableState(w.claimDurableState)
	w.owedWorkerEvents = supervision.supervisor.writeOwedWorkerEvents
	if w.pauses != nil {
		w.outbox.refreshPause = w.pauses.service.Refresh
	}
	w.attachIdleRelease(supervision)
	w.workspaceHeld = workspaceHeldBy(supervision.supervisor.deps.Runtime, w.stateDir)
}

func idleRelease(cfg config.Config) (config.IdleReleaseConfig, bool) {
	k := cfg.Runtime.Kubernetes
	if cfg.Runtime.Name != "kubernetes" || k == nil || !k.IdleRelease.Releases() {
		return config.IdleReleaseConfig{}, false
	}
	return k.IdleRelease, true
}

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
	w.outbox.idleReleases = true
	w.outbox.pauseStopViews = supervision.issueStopViews
}
