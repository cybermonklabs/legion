package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/readiness"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	dispatchroles "github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/startup"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/listenfd"
)

func (state *startupState) startAccessLines() func() {
	outcomes := accesslog.NewLineCounter(state.met, accesslog.LinesMetric, "Access lines")
	warn := logging.NewCloudHandler(os.Stderr).WithAttrs([]slog.Attr{slog.String("queue", "access")})
	state.accessLines = accesslog.NewLines(os.Stderr, warn, outcomes, queuedWriteCap, queuedByteCap)
	accesslog.SetOutput(state.accessLines)
	return func() { closeAccessLines(state.accessLines, accessDrainBound) }
}

func (state *startupState) listenWhileStarting() {
	if !state.boot.MigrateStep {
		return
	}
	listener, err := state.listen()
	if err != nil {
		slog.Error("dispatch: listen", "addr", state.boot.ListenAddr, "error", err)
		state.exit(1)
	}
	state.listener = listener
	state.gate = newReadinessGate(state.met.Handler())
	state.observer = accesslog.NewObserver(state.met, nil)
	state.server = state.httpServer(state.gate, state.observer)
	state.serveErr = startServing(state.ctx, state.cancel, state.server, listener)
}

func (state *startupState) httpServer(handler http.Handler, observer *accesslog.Observer) *http.Server {
	server := newHTTPServer(handler, observer, httpanswer.Options{Bounds: httpanswer.Bounds{Whole: state.boot.HTTPWholeAnswerBound}, Metrics: state.met})
	server.Handler = recordRequestStarts(server.Handler)
	return server
}

func (state *startupState) stopEarlyHTTP() {
	if state.gate != nil && state.gate.served.Load() == nil {
		drain, stop := context.WithTimeout(context.Background(), httpDrainBeforeDocuments)
		defer stop()
		_ = state.server.Shutdown(drain)
		_ = state.listener.Close()
	}
}

func (state *startupState) exitBoot() {
	state.cancel()
	state.stopEarlyHTTP()
	if state.stopping.registration != nil {
		deregisterAfterDrain(clock.Real(), state.stopping.registration)(time.Now().Add(deregisterTimeout))
	}
	closeAccessLines(state.accessLines, accessDrainBound)
	if state.boot.MigrateStep && state.signals.Err() != nil {
		slog.Info("dispatch: stopped before opening application routes")
		state.exit(0)
	}
	state.exit(1)
}

func (state *startupState) registerBeforeLoops() bool {
	if !state.boot.MigrateStep {
		return true
	}
	registration, err := state.joinProcessRegistry()
	if err != nil {
		if state.signals.Err() != nil {
			slog.Info("dispatch: stopped while waiting for admission to the registry of live server processes")
			return false
		}
		slog.Error("dispatch: register this server process", "error", err)
		state.exitBoot()
	}
	state.stopping.registration = registration
	return true
}

func (state *startupState) joinProcessRegistry() (*processes.Registration, error) {
	registration, err := joinRegistry(state.ctx, state.database, processes.Instance{
		Commit:             buildCommit,
		DashboardBuild:     state.release.DashboardBuild,
		SigningKeys:        state.signingKey.Fingerprints(),
		SchemaVersion:      pmdoc.SchemaVersion(),
		SchemaCreatable:    pmdoc.SchemaCreatable(),
		EmbedderIdentity:   state.embedderIdentity(),
		FileStore:          state.fileStore != nil,
		MergeableReadSince: state.mergeableReadSince,
	}, state.release.DashboardAssets, state.gate, state.boot.BootProbe)
	if err == nil {
		registrationTestHooks(registration)
	}
	return registration, err
}

const slashRequeueLine = "dispatch: queued the search items named with a '/' again, for the worker to write as this build names them"

func agreedOnBuild(commit string, cutover func(context.Context, pgx.Tx) (func(), error)) func(context.Context, pgx.Tx) (func(), error) {
	return func(ctx context.Context, tx pgx.Tx) (func(), error) {
		queued, requeue := store.RequeueSlashNamedSearchItems(ctx, tx, commit)
		handed, err := cutover(ctx, tx)
		if err != nil {
			return nil, err
		}
		var committed func()
		if queued > 0 || handed != nil {
			committed = func() {
				if queued > 0 {
					slog.Info(slashRequeueLine, "rows", queued)
				}
				if handed != nil {
					handed()
				}
			}
		}
		if requeue != nil {
			return committed, fmt.Errorf("%w: %w", startup.ErrAgreedUndone, requeue)
		}
		return committed, nil
	}
}

func (state *startupState) embedderIdentity() string {
	if state.embedder == nil {
		return ""
	}
	return state.embedder.Identity()
}

func (state *startupState) prepareServer() {
	ctx, database, appCtx := state.ctx, state.database, state.appCtx
	boot, natsClient := state.boot, state.natsClient
	cancel := state.cancel
	intakes, waitCancel := state.intakes, state.waitCancel
	leases, runner, shares := state.leases, &state.runner, state.shares
	textVersionsEventsWake, textVersionsReleasedWake := state.wakes.textVersionsEvents, state.wakes.textVersionsReleased
	var announcements startup.Publisher
	if natsClient != nil {
		announcements = natsClient
	}
	announcer := startup.New(startup.Deps{
		Pool: database.Pool, Publisher: announcements, Commit: buildCommit, TupleKinds: refs.TupleKinds,
		MembershipWake: state.wakes.announcerMembership, AnnouncedWake: state.wakes.announcerAnnounced,
		Lists:  startup.BuildLists{Emits: model.RecordEventTypes, EmitsFields: model.RecordEventFields},
		Agreed: agreedOnBuild(buildCommit, issues.DeliveryRankCutover(core.Deps{Store: database, Events: state.broker}, buildCommit)),
	})

	routesHandler, background := routes.New(appCtx, app.MountAPI, boot.Roles)
	if boot.Roles.Has(dispatchroles.API) {
		if err := background.PrepareOpenAPI(); err != nil {
			slog.Error("dispatch: prepare the /api/v2 OpenAPI document", "error", err)
			cancel()
			intakes.wait()
			state.stopGitHubRate()
			state.exitBoot()
		}
	}
	if moved, refused, err := background.DeliveryChanges.Move(ctx); err != nil {
		slog.Warn("dispatch: move the delivery changes left pending into the change log; the hub's moves take them", "error", err)
	} else if moved > 0 || refused {
		slog.Info("dispatch: moved the delivery changes left pending into the change log", "moved", moved, "rest_waits_for_the_lock", refused)
	}
	runner.startJob(jobListenerHub, func() { state.listenerHub.Run(ctx) })
	runner.startJob(jobEventWakes, func() { state.logWaker.Run(ctx) })
	serving := state.serving
	var fillStopped <-chan struct{}
	if runner.allows(jobKeywordFill) {
		if boot.SearchFillOff {
			bounds := searchFillBounds(boot.SearchFillLockTimeout)
			bounds.client = cmp.Or(boot.SearchFillReadTimeout, bounds.client)
			slog.Info(searchFillDeferredLine, append([]any{"setting", "DISPATCH_SEARCH_FILL", "value", "off"},
				searchFillTableRows(ctx, database.Pool, clock.Real(), bounds)...)...)
		} else {
			fillStopped = runner.startTrackedJob(jobKeywordFill, func() {
				if err := textversions.Run(ctx, textversions.Config{
					Leases:         leases.keywordFill,
					Horizon:        background.EventHorizon(),
					Pause:          state.fillPause(leases.keywordFill, keywordPauseLines),
					Serving:        serving,
					Events:         textVersionsEventsWake,
					Released:       textVersionsReleasedWake,
					StandbyRetry:   boot.SearchFillStandbyRetry,
					TestHooks:      boot.searchFillTestHooks(),
					ReleaseTimeout: boot.SearchFillReleaseTimeout,
				}); err != nil {
					slog.Error("dispatch: start the keyword fill", "error", err)
				}
			})
		}
	}
	waitFill := func() { waitForJob(fillStopped) }
	applyCoverageSettings(boot)
	countsStopped := runner.startTrackedJob(jobSearchCoverageCounts, func() {
		embedqueue.RunCounts(ctx, embedqueue.CountsDeps{Store: database, Serving: serving})
	})
	upkeepRecountStopped := runner.startTrackedJob(jobSearchUpkeepRecount, func() {
		embedqueue.RunUpkeepRecount(ctx, embedqueue.CountsDeps{Store: database, Serving: serving})
	})
	state.countStops = []stopStep{
		{jobs[jobSearchCoverageCounts].name, func() { waitForJob(countsStopped) }},
		{jobs[jobSearchUpkeepRecount].name, func() { waitForJob(upkeepRecountStopped) }},
	}
	waitPush := state.startPush()
	runner.startShares(ctx, shares)
	var keepWarmStopped <-chan struct{}
	if state.keepWarm != nil {
		keepWarmStopped = runner.startTrackedJob(jobEmbedderKeepWarm, func() {
			embed.KeepWarm(ctx, clock.Real(), boot.Embedder.KeepWarmInterval, state.keepWarm, slog.Default())
		})
	}
	waitKeepWarm := func() { waitForJob(keepWarmStopped) }
	exitAfterIntakes := func() {
		cancel()
		intakes.wait()
		waitFill()
		waitAll(state.countStops)
		waitCancel()
		state.waitMergeReads()
		state.waitMergeBot()
		waitPush()
		state.stopGitHubRate()
		state.exitBoot()
	}
	state.announcer = announcer
	state.background = background
	state.routesHandler = routesHandler
	state.waitFill = waitFill
	state.waitPush = waitPush
	state.waitKeepWarm = waitKeepWarm
	state.exitAfterIntakes = exitAfterIntakes
}

func (r *jobRunner) startShares(ctx context.Context, shares *accesslog.Shares) {
	r.startJob(jobCallerShares, func() { shares.Run(context.WithoutCancel(ctx)) })
}

func (state *startupState) serve() {
	ctx, cancel, database := state.ctx, state.cancel, state.database
	boot, routesHandler, met := state.boot, state.routesHandler, state.met
	natsClient, outboxPublisher, fileStore := state.natsClient, state.outboxPublisher, state.fileStore
	announcer, issuerHealth, signIn := state.announcer, state.issuerHealth, state.signIn
	exitAfterIntakes, leases, runner := state.exitAfterIntakes, state.leases, &state.runner
	appCtx := state.appCtx
	registered, ciInstance := &state.registered, state.ciInstance
	serving := state.serving
	intakes, waitFill := state.intakes, state.waitFill
	waitCancel := state.waitCancel
	waitKeepWarm := state.waitKeepWarm
	sweeper := state.sweeper
	gitHubReadCopy, reconcile := state.gitHubReadCopy, state.reconcile
	decisionStep := state.decisionStep
	var reads *gitHubReads
	if gitHubReadCopy != nil {
		reads = &gitHubReads{recordCopy: gitHubReadCopy, runs: map[githubreads.Read]bool{
			githubreads.WebhookRedelivery:  sweeper != nil,
			githubreads.ArchitectureImport: appCtx.Architecture().HasApp(),
			githubreads.DeliveryReconcile:  reconcile != nil && reconcile.HasApp(),
		}, ciReconcileActive: state.ciPollingActive.Load}
	}
	var release *readiness.Build
	if !boot.MigrateStep {
		release = &state.release
	}
	var outbox outboxStatus
	if state.replyPath != nil {
		outbox = state.replyPath
	}
	health := natsHealth{client: natsClient, outbox: outbox, presence: state.presence, roleDelivery: boot.RoleDelivery, access: state.natsAccess}
	handler := dispatchHandler(routesHandler, met, database, release, clock.Deadline{}, health, outboxPublisher, fileStore, buildCommit, announcer,
		// kept for one release: decisions-step
		decisionStep,
		issuerHealth, reads)
	if !boot.MigrateStep {
		state.server = state.httpServer(handler, accesslog.NewObserver(met, mountedMethods()))
		var err error
		if state.listener, err = state.listen(); err != nil {
			slog.Error("dispatch: listen", "addr", boot.ListenAddr, "error", err)
			exitAfterIntakes()
		}
		if state.stopping.registration, err = state.joinProcessRegistry(); err != nil {
			if state.signals.Err() != nil && errors.Is(err, context.Canceled) {
				intakes.wait()
				waitFill()
				waitAll(state.countStops)
				waitKeepWarm()
				waitCancel()
				state.waitMergeReads()
				state.waitMergeBot()
				state.waitPush()
				slog.Info("dispatch: stopped while waiting for admission to the registry of live server processes")
				return
			}
			slog.Error("dispatch: register this server process", "error", err)
			exitAfterIntakes()
		}
	}
	registration := state.stopping.registration
	registered.Store(registration)
	refreshRegistrySchema(ctx, registration)
	registerPoolMetrics(met, database.Pool, registration)
	sendLastStamps := startCommitStamps(ctx, clock.Real(), runner, state.broker.Delivery(), database.Pool)
	deregister := deregisterAfterDrain(clock.Real(), registration)
	var exitDeadline time.Time
	beginStop := func(by time.Time) {
		exitDeadline = by
		state.beginStop(by)
	}
	afterDrain := func() {
		deregisterBeside(func() { sendLastStamps(exitDeadline) }, func() { deregister(exitDeadline) })
	}
	ciInstance.set(registration.ID)
	state.embeddingStopped = state.startEmbeddingQueue()
	runner.startJob(jobSearchCoverageReport, func() {
		embedqueue.RunReport(ctx, embedqueue.ReportDeps{
			Store: database, Leases: leases.jobs[jobSearchCoverageReport], Identity: state.embedderIdentity(),
			Window: boot.SearchCoverageWindow, Interval: cmp.Or(boot.LeaseInterval, embedqueue.ReportInterval),
			Log: state.log,
		})
	})
	runner.startJob(jobRegistryPrune, func() {
		processes.RunPrune(ctx, database.Pool, leases.jobs[jobRegistryPrune], boot.LeaseInterval)
	})
	if !boot.MigrateStep {
		state.startAnnouncer()
	}
	state.awaitPrivateProjects()
	if boot.MigrateStep {
		state.observer.Mount(mountedMethods())
		if !state.gate.openAfterRegistration(ctx, handler) {
			cancel()
			waitForJob(state.embeddingStopped)
			exitAfterIntakes()
		}
		slog.Info("dispatch: readiness gate opened")
		state.startEventStoreMigrations()
		state.startSearchIndexBuildOnceReady()
		if !boot.TextTreeFillOff {
			state.startTextTreeFill()
		}
		state.startMeaningVectorIndexBuild()
		state.startAnnouncer()
		// kept for one release: decisions-step
		if !boot.DecisionsStepHeld() {
			runner.startJob(jobDecisionStep, func() { decisionStep.Run(ctx, decisionsStepInterval(boot)) })
		}
	}
	var repairWorkers sync.WaitGroup
	startBootRepairs(ctx, &repairWorkers, runner, leases.jobs[jobBootRepairs], &bootRepairDeps{
		Deps: appCtx.APIDeps(), people: state.people, canRevoke: signIn != nil,
		issueLeases: leases.jobs[jobIssueAskRepair], retry: boot.BootRepairRetry, leaseInterval: boot.LeaseInterval,
		repairParentStatuses: boot.MigrateStep,
	})
	state.testerWaitsStopped = runner.startTrackedJob(jobTesterWaitNotices, func() {
		api.RunTesterWaitNotices(ctx, appCtx.APIDeps(), 0)
	})
	state.upkeepStopped = runner.startTrackedJob(jobSearchUpkeep, func() {
		select {
		case <-ctx.Done():
			return
		case <-serving:
		}
		upkeep.Run(ctx, upkeep.Config{Leases: leases.upkeep, Wake: state.wakes.upkeep, ReleaseTimeout: boot.SearchFillReleaseTimeout})
	})
	slog.Info("dispatch: jobs", "jobs", strings.Join(runner.started, ", "))
	close(serving)
	if !boot.MigrateStep {
		state.serveErr = startServing(ctx, cancel, state.server, state.listener)
	}
	exitDeadline, err := serveUntilStopped(ctx, cancel, state.serveErr, registration.Lost(), beginStop,
		state.planShutdown(&repairWorkers, afterDrain))
	state.exitDeadline = exitDeadline
	if err != nil {
		slog.Error("dispatch: serve", "error", err)
		state.stopping.wait(jobs[jobGitHubRatePublisher].name, state.stopGitHubRate)
		state.exit(1)
	}
}

func deregisterBeside(sendLast, deregister func()) {
	var sending sync.WaitGroup
	sending.Go(sendLast)
	deregister()
	sending.Wait()
}

func startCommitStamps(ctx context.Context, c clock.Clock, runner *jobRunner, delivery *events.LiveDelivery, pool *store.Pool) (sendLast func(by time.Time)) {
	stopped := runner.startTrackedJob(jobCommitStamps, func() { delivery.Run(ctx, pool) })
	return func(by time.Time) {
		waitForJob(stopped)
		sending, cancel := c.WithDeadline(context.WithoutCancel(ctx), by)
		defer cancel()
		delivery.SendLast(sending, pool)
	}
}

func (state *startupState) planShutdown(repairWorkers *sync.WaitGroup, deregister func()) shutdownPlan {
	background := state.background
	grace := shutdownGrace(state.boot)
	return shutdownPlan{
		progress: &state.stopping, server: state.server, documents: state.documentService, pool: state.database.Pool,
		background: slices.Concat([]stopStep{
			{"background work of the API", background.Wait},
			{jobs[jobIssueAskRepair].name + ", " + jobs[jobBootRepairs].name, repairWorkers.Wait},
			{jobs[jobArchitectureImport].name, state.appCtx.Architecture().Close},
			{jobs[jobKeywordFill].name, state.waitFill},
		}, state.countStops, []stopStep{
			{jobs[jobEmbedderKeepWarm].name, state.waitKeepWarm},
			{jobs[jobMergeGroupCancel].name, state.waitCancel},
			{jobs[jobMergeStateReads].name, state.waitMergeReads},
			{jobs[jobMergeBot].name, state.waitMergeBot},
			{jobs[jobSearchUpkeep].name, func() { waitForJob(state.upkeepStopped) }},
			{jobs[jobTesterWaitNotices].name, func() { waitForJob(state.testerWaitsStopped) }},
			{jobs[jobEmbeddingQueue].name, func() { waitForJob(state.embeddingStopped) }},
			{jobs[jobPushSender].name, state.waitPush},
		}),
		intakes: state.intakes, stopAdmission: background.Stop, running: background.Running,
		deregister: deregister, outboxStopped: state.outboxStopped,
		grace: grace, httpDrain: cmp.Or(state.boot.HTTPDrain, httpDrainWithin(grace)),
		probes: shutdownProbes(state.boot.ShutdownProbe), lines: state.accessLines,
	}
}

func (state *startupState) startEmbeddingQueue() <-chan struct{} {
	if !state.runner.allows(jobEmbeddingQueue) {
		return nil
	}
	if state.embedder != nil {
		slog.Info("dispatch: starting embedding queue")
	}
	return state.runner.startTrackedJob(jobEmbeddingQueue, func() {
		embedqueue.Run(state.ctx, embedqueue.Deps{
			Store: state.database, Embedder: state.embedder, Leases: state.leases.embeddingQueue,
			Wake: state.wakes.embeddings, ReleaseTimeout: state.boot.SearchFillReleaseTimeout,
		}.Paced())
	})
}

const (
	defaultListenPort = "8766"
	defaultEnvoyURL   = "http://127.0.0.1:9020"
	readHeaderTimeout = 10 * time.Second
	idleTimeout       = 650 * time.Second
)

func listenDispatch(boot bootConfig) (net.Listener, error) {
	if boot.ListenSocket != nil {
		return listenfd.Adopt(*boot.ListenSocket)
	}
	return net.Listen("tcp", boot.ListenAddr)
}

func (state *startupState) listen() (net.Listener, error) {
	listener, err := listenDispatch(state.boot)
	if err == nil {
		state.holds.failServeOnSignal(listener)
	}
	return listener, err
}

const announcerStartLine = "dispatch: starting the build announcer"

func (state *startupState) startAnnouncer() {
	slog.Info(announcerStartLine)
	state.runner.startJob(jobStartupAnnouncer, func() { state.announcer.Run(state.ctx) })
}
