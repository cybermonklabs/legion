package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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

func (w *workflowRuntime) overMoved(issue string, left bool) {
	if sup := w.overSupervisor.Load(); sup != nil {
		sup.overMoved(issue, left)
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
	written := false
	err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, row := range rows {
			added, err := enqueueOutboxRow(ctx, tx, w.records, row)
			if err != nil {
				return fmt.Errorf("enqueue a %s row of %s: %w", row.Kind, issue, err)
			}
			written = written || added
		}
		return nil
	})
	return err == nil && written, err
}

func enqueueOutboxRow(ctx context.Context, tx pgx.Tx, records record.Store, row record.OutboxRow) (bool, error) {
	if row.Kind == record.OutboxKindNotice {
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			return false, err
		}
		if notice, ok := payload.(record.Notice); ok && notice.Update != nil {
			queued, err := records.MarkProcessed(ctx, tx, "update-stalled-notice-queued", row.Issue+"/"+notice.Update.Round)
			if err != nil || !queued {
				return false, err
			}
		}
	}
	err := records.Enqueue(ctx, tx, row)
	return err == nil, err
}

func (w *workflowRuntime) newOutbox(publisher notify.Roles, sup *supervisor, trees outboxTrees, steps []record.DesignStep, controllerLaunched bool) *outbox {
	runner := newOutbox(w.pool, w.records, w.dispatch, publisher, sup, trees, w.tokens, w.handlers, w.owedTaskDelivered, w.deliverCorePoint, w.clockNow,
		steps, w.projectID, w.dispatchProject, w.stateDir, w.githubAPI, w.repositories, w.acts, controllerLaunched, w.log)
	runner.planRole = planRoleOf(w.bootStore).withOpenPlans(w.bootStore)
	// The workflow stamps a row's due time by the daemon's clock and the store by the database's, so a row is due once
	// either clock has reached it.
	runner.now = func() time.Time {
		daemon, wall := w.clockNow(), time.Now()
		if wall.After(daemon) {
			return wall
		}
		return daemon
	}
	if w.taskIssues != nil {
		runner.readAffectedIssue = w.readAffectedTaskIssue
		runner.wakeFoldTasks = w.readAdmittedTask
		runner.checkAutomaticClose = w.readAutomaticCloseWait
		runner.readIssueAgain = w.readIssueAgain
		runner.requestRoster = w.taskIssues.requestRoster
		runner.releaseOutsideForTeam = w.releaseExecutingTeamTasks
		runner.wakeTaskSlot = w.wakeTaskSlotSoon
	}
	runner.putProjectController, runner.controllerP0 = w.putProjectController, w.controllerP0
	runner.requestClose, runner.closeState = w.requestClose, w.closeState
	runner.refreshSelectedClaims = w.refreshSelectedClaimStates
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
	w.outbox = w.newOutbox(supervision.plan.roles(supervision.cfg.EnvoyURL, w.pool, w.log),
		supervision.supervisor, supervision.supervisor.store, supervision.cfg.Gates.Steps(),
		supervision.cfg.ControllerLaunch == config.ControllerLaunchDaemon)
	w.outbox.reportSender = publisher.Send
	w.outbox.readNoticeSession = publisher.ReadSessionRegistration
	w.outbox.hold, w.outbox.beforeStartTask = supervision.plan.holdOutbox, supervision.plan.beforeStartTask
	w.outbox.passedStartStop, w.outbox.beforeStartRecord = supervision.plan.passedStartStop, supervision.plan.beforeStartRecord
	w.completeReport = api.NewReportCompleter(api.Options{
		Pool: w.pool, Record: w.records, Handlers: w.handlers,
		Project: w.projectID, Completions: w.runner,
		Tokens: w.apps, GitHubAPI: w.githubAPI, Log: w.log,
		Stopping:          supervision.stopping,
		RepositoryRenames: supervision.cfg.RepositoryRenames, Serving: w.repositories.serving,
		WorkingCopyArg: w.engine.WorkingCopyArg,
	})
	w.outbox.readRunReport = w.readRunReport
	w.outbox.prepareReport = w.prepareReport
	w.outbox.laneCount = supervision.plan.outboxLaneCount
	w.outbox.coreClock = supervision.plan.clock
	w.outbox.beforeStatusWrite, w.outbox.failFinish = supervision.plan.beforeOutboxStatusWrite, supervision.plan.failOutboxFinish
	w.outbox.issueLocks = w.issueLocks
	w.dropConsumedEvent = supervision.plan.dropConsumedEvent
	w.outbox.release, w.releaseMark = supervision.plan.release, supervision.plan.release
	w.taskEnds = supervision.plan.taskEnds
	w.releaseStopped = supervision.releaseStopped
	w.outbox.releaseStopped = w.releaseStopped
	w.outbox.gitOrigin = supervision.cfg.GitOrigin
	w.outbox.alerts, w.outbox.sendAlerts = w.alerts, supervision.alerts
	w.outbox.podEnded = w.podEndsOn(supervision.supervisor.deps.Runtime)
	w.outbox.prepareHandover = w.prepareHandover
	w.outbox.sweepEvery = w.outboxSweep
	w.outbox.engine = w.engine
	if w.engine != nil {
		w.outbox.ownerStepWorkingCopy = func(ctx context.Context, issue record.Issue, owner supervise.Claim, task string) (string, ownerStepPlacement, error) {
			return w.ownerStepWorkingCopy(ctx, supervision.runtime, supervision.plan.codexIssues, issue, owner, task)
		}
		supervision.finalKept = w.engine.CountLateFinal
		supervision.olderPluginTasks = w.olderPluginTasks
	}
	w.outbox.catchUps = w.catchUps
	if w.gatewayClassLane.Load() != nil {
		w.outbox.runs = everyLaneButGatewayClass
	}
	w.outboxWake.Store(w.outbox)
	w.limits = supervision.supervisor.deps.Limits
	supervision.supervisor.deps.RefreshHeld = w.noticeHeldRefresh
	supervision.supervisor.OnDurableState(w.claimDurableState)
	w.owedWorkerEvents = supervision.supervisor.writeOwedWorkerEvents
	if w.pauses != nil {
		w.outbox.refreshPause = w.pauses.service.Refresh
	}
	w.attachPodPass(supervision)
	w.workspaceHeld = workspaceHeldBy(supervision.supervisor.deps.Runtime, w.stateDir)
}

func (w *workflowRuntime) attachPodPass(supervision *supervision) {
	podRuntime, ok := supervision.supervisor.deps.Runtime.(issuePods)
	if !ok {
		return
	}
	w.idleStore, w.idleRuntime = supervision.supervisor.store, podRuntime
}
