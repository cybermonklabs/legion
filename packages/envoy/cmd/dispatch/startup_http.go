//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-9444
//envoyboundary:allow handle bus.Client.Conn dispatch://INFRA-9444
//envoyboundary:allow handle bus.Client.JS dispatch://INFRA-9444
package main

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/readiness"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/startup"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/listenfd"
	"github.com/sjawhar/envoy/topology"
)

func (state *startupState) listenWhileStarting() {
	if !state.boot.MigrateStep {
		return
	}
	listener, err := listenDispatch(state.boot)
	if err != nil {
		slog.Error("dispatch: listen", "addr", state.boot.ListenAddr, "error", err)
		os.Exit(1)
	}
	state.listener = listener
	state.gate = newReadinessGate(state.met.Handler())
	state.observer = accesslog.NewObserver(state.met, nil)
	state.server = newHTTPServer(state.gate, time.Now, state.observer)
	if state.boot.TestHooksEnabled {
		state.server.Handler = accesslog.RecordRequestStart(state.server.Handler)
	}
	state.serveErr = startServing(state.cancel, state.server, listener)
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
	if state.registration != nil {
		deregisterAfterDrain(state.registration)()
	}
	if state.boot.MigrateStep && state.signals.Err() != nil {
		slog.Info("dispatch: stopped before opening application routes")
		os.Exit(0)
	}
	os.Exit(1)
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
	state.registration = registration
	return true
}

func (state *startupState) joinProcessRegistry() (*processes.Registration, error) {
	embedderIdentity := ""
	if state.embedder != nil {
		embedderIdentity = state.embedder.Identity()
	}
	return joinRegistry(state.ctx, state.database, processes.Instance{
		Commit:             buildCommit,
		DashboardBuild:     state.release.DashboardBuild,
		SigningKeys:        state.signingKey.Fingerprints(),
		SchemaVersion:      pmdoc.SchemaVersion(),
		SchemaCreatable:    pmdoc.SchemaCreatable(),
		EmbedderIdentity:   embedderIdentity,
		FileStore:          state.fileStore != nil,
		MergeableReadSince: state.mergeableReadSince,
	}, state.release.DashboardAssets, state.gate)
}

func (state *startupState) prepareServer() {
	ctx, database, appCtx := state.ctx, state.database, state.appCtx
	boot, natsClient := state.boot, state.natsClient
	cancel := state.cancel
	answersLatency, waitIntakes, waitCancel := state.answersLatency, state.waitIntakes, state.waitCancel
	leases := state.leases
	textVersionsLeases := leases.textVersions
	textVersionsEventsWake, textVersionsReleasedWake := state.wakes.textVersionsEvents, state.wakes.textVersionsReleased
	var announcements startup.Publisher
	if natsClient != nil {
		announcements = natsClient
	}
	announcer := startup.New(startup.Deps{
		Pool: database.Pool, Publisher: announcements, Commit: buildCommit, TupleKinds: refs.TupleKinds,
		MembershipWake: state.wakes.announcerMembership, AnnouncedWake: state.wakes.announcerAnnounced,
		Lists:                    startup.BuildLists{Emits: model.RecordEventTypes, EmitsFields: model.RecordEventFields},
		Agreed:                   api.DeliveryRankCutover(api.Deps{Store: database, Events: state.broker}, buildCommit),
		TestCutoverHoldDirectory: boot.TestCutoverHoldDirectory,
	})

	routesHandler, background := routes.New(appCtx)
	if err := background.PrepareOpenAPI(); err != nil {
		slog.Error("dispatch: prepare the /api/v2 OpenAPI document", "error", err)
		cancel()
		waitIntakes()
		state.stopGitHubRate()
		state.exitBoot()
	}
	go state.listenerHub.Run(ctx)
	serving := state.serving
	fillStopped := make(chan struct{})
	if boot.SearchFillOff {
		close(fillStopped)
		bounds := searchFillBounds(boot.SearchFillLockTimeout)
		if boot.SearchFillReadTimeout > 0 {
			bounds.client = boot.SearchFillReadTimeout
		}
		slog.Info(searchFillDeferredLine, append([]any{"setting", "DISPATCH_SEARCH_FILL", "value", "off"},
			searchFillTableRows(ctx, database.Pool, clock.Real(), bounds)...)...)
	} else {
		go func() {
			defer close(fillStopped)
			if err := textversions.Run(ctx, textversions.Config{
				Leases:         textVersionsLeases,
				Horizon:        background.EventHorizon(),
				Latency:        answersLatency,
				Serving:        serving,
				Events:         textVersionsEventsWake,
				Released:       textVersionsReleasedWake,
				StandbyRetry:   boot.SearchFillStandbyRetry,
				ShortTestHold:  boot.SearchFillShortHold,
				ReleaseTimeout: boot.SearchFillReleaseTimeout,
			}); err != nil {
				slog.Error("dispatch: start the keyword fill", "error", err)
			}
		}()
	}
	waitFill := func() { <-fillStopped }
	if boot.CoverageFillTimeout > 0 {
		embedqueue.ShortenCoverageFillTimeoutForTest(boot.CoverageFillTimeout)
	}
	if boot.CoverageFillBackoff > 0 {
		embedqueue.ShortenCoverageBackoffForTest(boot.CoverageFillBackoff)
	}
	if boot.CoverageStatementTimeout > 0 {
		embedqueue.ShortenCoverageBoundForTest(boot.CoverageStatementTimeout)
	}
	if boot.CoverageFillFailures > 0 {
		embedqueue.FailCoverageFillsForTest(boot.CoverageFillFailures)
	}
	countsStopped := make(chan struct{})
	go func() {
		defer close(countsStopped)
		embedqueue.RunCounts(ctx, embedqueue.CountsDeps{Store: database, Serving: serving})
	}()
	waitCounts := func() { <-countsStopped }
	waitPush := state.startPush()
	sharesStopped := make(chan struct{})
	go func() {
		defer close(sharesStopped)
		state.shares.Run(ctx)
	}()
	waitShares := func() { <-sharesStopped }
	exitAfterIntakes := func() {
		cancel()
		waitIntakes()
		waitFill()
		waitCounts()
		waitShares()
		waitCancel()
		waitPush()
		state.stopGitHubRate()
		state.exitBoot()
	}
	state.announcer = announcer
	state.background = background
	state.routesHandler = routesHandler
	state.waitFill = waitFill
	state.waitCounts = waitCounts
	state.waitPush = waitPush
	state.waitShares = waitShares
	state.exitAfterIntakes = exitAfterIntakes
}

func (state *startupState) serve() {
	ctx, cancel, database := state.ctx, state.cancel, state.database
	boot, routesHandler, met := state.boot, state.routesHandler, state.met
	natsClient, outboxPublisher, fileStore := state.natsClient, state.outboxPublisher, state.fileStore
	announcer, signIn, serviceTokens := state.announcer, state.signIn, state.serviceTokens
	exitAfterIntakes, leases := state.exitAfterIntakes, state.leases
	documentService, appCtx := state.documentService, state.appCtx
	registered, ciInstance := &state.registered, state.ciInstance
	serving, background := state.serving, state.background
	waitIntakes, waitFill, waitCounts := state.waitIntakes, state.waitFill, state.waitCounts
	waitShares, waitCancel := state.waitShares, state.waitCancel
	outboxStopped := state.outboxStopped
	appCfg, sweeper := state.appCfg, state.sweeper
	gitHubReadCopy, reconcile := state.gitHubReadCopy, state.reconcile
	decisionStep := state.decisionStep
	var reads *gitHubReads
	if appCfg != nil {
		reads = &gitHubReads{recordCopy: gitHubReadCopy, runs: map[githubreads.Read]bool{
			githubreads.WebhookRedelivery:  sweeper != nil,
			githubreads.ArchitectureImport: appCtx.Architecture().HasApp(),
			githubreads.DeliveryReconcile:  reconcile.HasApp(),
		}, ciReconcileActive: state.ciPollingActive.Load}
	}
	var release *readiness.Build
	if !boot.MigrateStep {
		release = &state.release
	}
	handler := dispatchHandler(routesHandler, met, database, release, clock.Deadline{}, natsHealth{client: natsClient, presence: state.presence}, outboxPublisher, fileStore, buildCommit, announcer,
		// kept for one release: decisions-step
		decisionStep,
		issuers{signIn: signIn, serviceTokens: serviceTokens}, reads)
	if !boot.MigrateStep {
		state.server = newHTTPServer(handler, time.Now, accesslog.NewObserver(met, mountedMethods()))
		if boot.TestHooksEnabled {
			state.server.Handler = accesslog.RecordRequestStart(state.server.Handler)
		}
		var err error
		if state.listener, err = listenDispatch(boot); err != nil {
			slog.Error("dispatch: listen", "addr", boot.ListenAddr, "error", err)
			exitAfterIntakes()
		}
		if state.registration, err = state.joinProcessRegistry(); err != nil {
			if state.signals.Err() != nil && errors.Is(err, context.Canceled) {
				waitIntakes()
				waitFill()
				waitCounts()
				waitShares()
				waitCancel()
				state.waitPush()
				slog.Info("dispatch: stopped while waiting for admission to the registry of live server processes")
				return
			}
			slog.Error("dispatch: register this server process", "error", err)
			exitAfterIntakes()
		}
	}
	registration := state.registration
	registered.Store(registration)
	refreshRegistrySchema(ctx, registration)
	registerPoolMetrics(met, database.Pool, registration)
	ciInstance.set(registration.ID)
	state.startEmbeddingQueue()
	go processes.RunPrune(ctx, database.Pool, leases.registryPrune)
	if !boot.MigrateStep {
		state.startAnnouncer()
	}
	if boot.MigrateStep {
		state.observer.Mount(mountedMethods())
		if !state.gate.openAfterRegistration(ctx, handler) {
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
		if !boot.HoldDecisionsStep {
			go decisionStep.Run(ctx, decisionsStepInterval(boot))
		}
	}
	var repairWorkers sync.WaitGroup
	startBootRepairs(ctx, &repairWorkers, leases.bootRepairs, &bootRepairDeps{
		Deps: appCtx.APIDeps(), documents: documentService, people: state.people, canRevoke: signIn != nil,
		issueLeases: leases.issueAskRepair, retry: boot.BootRepairRetry, repairParentStatuses: boot.MigrateStep,
	})
	close(serving)
	if natsClient != nil {
		go awaitAuditControlBucket(ctx, natsClient, state.boot.NATSReplicas)
	}
	deferredIndexesDone := make(chan struct{})
	if boot.MigrateStep {
		close(deferredIndexesDone)
	} else {
		go func() {
			defer close(deferredIndexesDone)
			slog.Info(deferredIndexBuildLine)
			if err := database.MigrateDeferredIndexes(ctx); err != nil && ctx.Err() == nil {
				slog.Error("dispatch: apply deferred index migrations", "error", err)
			}
			if boot.TestHooksEnabled {
				slog.Info(deferredIndexBuildDoneLine)
			}
		}()
	}
	waitBackground := func() {
		background.Wait()
		repairWorkers.Wait()
		appCtx.Architecture().Close()
		waitFill()
		waitCounts()
		waitShares()
		waitCancel()
		state.waitPush()
		<-deferredIndexesDone
	}
	httpDrain := cmp.Or(boot.HTTPDrain, httpDrainBeforeDocuments)
	if !boot.MigrateStep {
		state.serveErr = startServing(cancel, state.server, state.listener)
	}
	exitDeadline, err := serveUntilStopped(ctx, cancel, state.server, state.serveErr, documentService, database.Pool, background.ArmExit, waitBackground, waitIntakes,
		deregisterAfterDrain(registration), registration.Lost(), outboxStopped, httpDrain, shutdownProbes(boot.ShutdownProbe))
	state.exitDeadline = exitDeadline
	if err != nil {
		slog.Error("dispatch: serve", "error", err)
		state.stopGitHubRate()
		os.Exit(1)
	}
}

func (state *startupState) startEmbeddingQueue() {
	if state.embedder != nil {
		slog.Info("dispatch: starting embedding queue")
	}
	go embedqueue.Run(state.ctx, embedqueue.Deps{Store: state.database, Embedder: state.embedder, Wake: state.wakes.embeddings}.Paced())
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

const announcerStartLine = "dispatch: starting the build announcer"

const deferredIndexBuildLine = "dispatch: applying the deferred index migrations"

const deferredIndexBuildDoneLine = "dispatch: deferred index migration pass ended"

func (state *startupState) startAnnouncer() {
	slog.Info(announcerStartLine)
	go state.announcer.Run(state.ctx)
}

var auditControlWaiting atomic.Bool

func awaitAuditControlBucket(ctx context.Context, natsClient *bus.Client, replicas int) {
	select {
	case <-ctx.Done():
		return
	case <-time.After(10 * time.Second):
	}
	for {
		var err error
		if natsClient.Connected() {
			_, err = bus.EnsureKeyValue(ctx, natsClient.Conn, natsClient.JS(), &nats.KeyValueConfig{Bucket: topology.AuditControlBucket, History: 1, Storage: nats.FileStorage, Replicas: max(replicas, 1)})
		} else {
			err = errors.New("NATS is not connected")
		}
		if err == nil {
			auditControlWaiting.Store(false)
			return
		}
		auditControlWaiting.Store(true)
		slog.Warn("dispatch: waiting for KV_"+topology.AuditControlBucket+", which this server opens after readiness", "error", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
}
