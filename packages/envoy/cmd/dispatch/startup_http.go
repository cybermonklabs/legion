package main

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/readiness"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	dispatchroles "github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/startup"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/listenfd"
)

// listenWhileStarting makes a step-on process listen after the publisher's stream check
// (up to 5 s to connect, then up to 5 s to read), before the database and release prerequisites.
// The readiness gate answers /livez, /readyz and /metrics from here and refuses every other path
// until serve opens it on the full handler, once the registry has admitted this process. A port
// clash or an unusable inherited socket ends the process with 1. A step-off process listens only
// in serve, once it has done the release work itself.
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
	// The server times every route's request (newHTTPServer) on an observer that knows no method
	// yet: mountedMethods reads the API's route table, whose handlers append events, and this runs
	// before openDatabase takes the copy lock (copylockorder), so serve mounts the methods before it
	// opens the gate. Until then the gate answers the probes and /metrics and refuses every other
	// path; none of those responses writes an access line.
	state.observer = accesslog.NewObserver(state.met, nil)
	state.server = newHTTPServer(state.gate, time.Now, state.observer)
	if state.boot.TestHooksEnabled {
		state.server.Handler = accesslog.RecordRequestStart(state.server.Handler)
	}
	state.serveErr = startServing(state.cancel, state.server, listener)
}

// stopEarlyHTTP drains and closes a step-on process's server while its gate is still closed.
// main defers it and exitBoot calls it, so a boot that stops before the gate opens leaves no
// listener behind; once the gate has opened, serveUntilStopped's shutdown drains the server.
func (state *startupState) stopEarlyHTTP() {
	if state.gate != nil && state.gate.served.Load() == nil {
		drain, stop := context.WithTimeout(context.Background(), httpDrainBeforeDocuments)
		defer stop()
		_ = state.server.Shutdown(drain)
		_ = state.listener.Close()
	}
}

// exitBoot ends a boot that will not serve: it cancels the boot's context, stops a step-on
// process's starting server and deregisters a registration already made. main's deferred stops do
// not run on os.Exit. A step-on process that a signal stopped exits 0, since it stopped before
// opening its application routes; every other exit here is 1.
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

// registerBeforeLoops registers a step-on process before the issuers' discovery, the outbox, the
// background loops and the intakes start. Its starting listener is already bound, so nothing that
// serves starts until the registry has admitted this build with its assets present. A step-off
// process registers in serve, once it has bound its listener, and this does nothing. It answers
// false when a signal ended the wait for admission, and main then returns.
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

// joinProcessRegistry enters this process into the registry of live server processes
// (joinRegistry) once the dashboard build's assets are stored. The row carries the document
// schema numbers this build reads and creates, which every process's document socket admission
// reads; the identity of its embedder, "" with none, the same string the embedding queue compares
// stored vectors with, from which every process's queue takes the one identity that embeds and
// drops (embedqueue, active.go); and whether it stores files in a bucket, which keeps an upload's
// bytes in its row as well while any live process has none, and refuses backfill-files meanwhile.
// Its mergeability barrier tells the window's readers when this process first required fresh reads.
// The gate is nil in step-off mode.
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
	leases, runner, shares := state.leases, &state.runner, state.shares
	textVersionsEventsWake, textVersionsReleasedWake := state.wakes.textVersionsEvents, state.wakes.textVersionsReleased
	// LEGION-781, INFRA-555: the announcer publishes server.started once each time every live
	// server process comes to serve one build (startup.Announcer), and /healthz reports the latest
	// announcement's commit as fleet_commit. serve starts it once this process is registered, and
	// a step-on process only once its readiness gate has also opened (startAnnouncer). A
	// process without NATS announces into the database and leaves the publish to a process whose
	// bus answers. It announces only the commit it registers under, with the relation kinds this
	// build writes as tuples, the list graph_edges' tuple arm renders.
	// In the transaction of a pass that finds every live process serving this build's own stamped
	// commit, it makes the delivery-rank cutover (api.DeliveryRankCutover) the first time, so the
	// cutover waits for the last live process of the release before, and commits with that
	// agreement; every later agreement finds it made.
	var announcements startup.Publisher
	if natsClient != nil {
		announcements = natsClient
	}
	announcer := startup.New(startup.Deps{
		Pool: database.Pool, Publisher: announcements, Commit: buildCommit, TupleKinds: refs.TupleKinds,
		MembershipWake: state.wakes.announcerMembership, AnnouncedWake: state.wakes.announcerAnnounced,
		Lists:  startup.BuildLists{Emits: model.RecordEventTypes, EmitsFields: model.RecordEventFields},
		Agreed: api.DeliveryRankCutover(api.Deps{Store: database, Events: state.broker}, buildCommit),
	})

	routesHandler, background := routes.New(appCtx, boot.Roles)
	// Only a process that serves the API serves the /api/v2 document.
	if boot.Roles.Has(dispatchroles.API) {
		if err := background.PrepareOpenAPI(); err != nil {
			slog.Error("dispatch: prepare the /api/v2 OpenAPI document", "error", err)
			cancel()
			waitIntakes()
			// exitBoot's os.Exit skips main's deferred stop of the rate publisher.
			state.stopGitHubRate()
			state.exitBoot()
		}
	}
	// Every registration on the process's one LISTEN hub has been made now - the loops' wakes,
	// the document rooms' room sync and, in routes.New above, the API's handler for the relay's
	// settle notices - so the hub dials and LISTENs on all of them here. A registration after
	// this line panics (pglisten.Hub). Nothing waits for its first connection: each subscriber
	// runs its own boot pass, and the hub signals every wake and every OnConnected callback
	// after each successful LISTEN, so a notice sent before this line costs a pass, never work.
	// Per-process worker for woken loops.
	runner.startJob(jobListenerHub, func() { state.listenerHub.Run(ctx) })
	// The keyword fill (textversions.Run) writes search_text_versions, the keyword table of each
	// past version of the searchable text, from the event log. It is a held duty, not a loop woken
	// per pass: one process holds its duty.Hold (search-text-versions-fill) for as long as it
	// serves and fills, its passes woken by every commit that wrote an event (its own wake on
	// api.EventsChannel, which configureWakes registers), and every other process stands by for the
	// hold, woken by a hold's release and a 10 s retry. A lease taken per pass (duty.RunWoken)
	// would move the fill between processes from pass to pass, and the pause each batch asks first
	// reads the answers reads of the process that writes (answersLatency). Its goroutine starts
	// here, once all it runs with exists, but the fill takes nothing and writes nothing until
	// serving closes, after the server listens and the registry of live server processes admits
	// this process (joinRegistry, in serve). So it never runs inside a migration, and never in a
	// process that the registry refuses or is still waiting to admit: its pause reads the answers
	// reads this process serves, and a process the registry has not admitted serves none. Every way
	// out from here waits for the fill (waitFill) only once ctx is cancelled, or exits without
	// waiting for it: once ctx is cancelled, a fill still waiting for serving returns at once,
	// having taken nothing, and a serving fill commits or rolls back its batch in flight and
	// releases its hold through the pool, before the pool closes. DISPATCH_SEARCH_FILL=off starts
	// no fill at all: the process says so once, with whether each table the fill writes holds a row
	// (searchFillTableRows). A process that does not start the job has nothing to wait for.
	serving := state.serving
	var fillStopped <-chan struct{}
	if runner.allows(jobKeywordFill) {
		if boot.SearchFillOff {
			bounds := searchFillBounds(boot.SearchFillLockTimeout)
			if boot.SearchFillReadTimeout > 0 {
				bounds.client = boot.SearchFillReadTimeout
			}
			slog.Info(searchFillDeferredLine, append([]any{"setting", "DISPATCH_SEARCH_FILL", "value", "off"},
				searchFillTableRows(ctx, database.Pool, clock.Real(), bounds)...)...)
		} else {
			// Held duty.
			fillStopped = runner.startTrackedJob(jobKeywordFill, func() {
				if err := textversions.Run(ctx, textversions.Config{
					Leases:         leases.keywordFill,
					Horizon:        background.EventHorizon(),
					Latency:        answersLatency,
					Serving:        serving,
					Events:         textVersionsEventsWake,
					Released:       textVersionsReleasedWake,
					StandbyRetry:   boot.SearchFillStandbyRetry,
					ReleaseTimeout: boot.SearchFillReleaseTimeout,
				}); err != nil {
					slog.Error("dispatch: start the keyword fill", "error", err)
				}
			})
		}
	}
	// waitFill waits for the keyword fill to stop; only a cancelled ctx stops it.
	waitFill := func() { waitForJob(fillStopped) }
	// The search coverage counts loop (embedqueue.RunCounts) keeps the counts GET
	// /api/v1/search/coverage reads: it fills them where no fill has ended, folds the delta rows the
	// counting triggers write every 10 s, and recounts every kind, each recount starting 11 minutes
	// less the recount's bound (coverageRecountTimeout) after the one before started, or at a random
	// time from 10 minutes up to that while the bound is under a minute, so a write the triggers
	// missed is counted within 11 minutes. It starts in a worker with an embedder or with none,
	// since the counts follow every write whatever embeds; its goroutine starts here, but like the
	// keyword fill it takes nothing and writes nothing until serving closes, so no start waits for a
	// count and the route answers 503 SEARCH_COVERAGE_NOT_FILLED until the first fill ends. Every
	// way out from here waits for it (waitCounts) before the pool closes: once ctx is cancelled it
	// returns at once, rolling back the fill, fold or recount in flight. The four
	// DISPATCH_TEST_COVERAGE_* settings, read only under DISPATCH_TEST_HOOKS=1, shorten the fill's
	// timeout, its first retry bound and the route's bound, and make fills fail, for a test of each.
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
	// Timer that stays.
	countsStopped := runner.startTrackedJob(jobSearchCoverageCounts, func() {
		embedqueue.RunCounts(ctx, embedqueue.CountsDeps{Store: database, Serving: serving})
	})
	waitCounts := func() { waitForJob(countsStopped) }
	// The share loop logs, at each UTC minute boundary, a line for each caller that held more than
	// a tenth of the database time this process charged in the minute that ended
	// (accesslog.Shares.Run). It sends no statement and holds nothing; once ctx is cancelled it
	// returns at once and logs nothing more. Every way out from here waits for it (waitShares).
	// Per-process worker.
	sharesStopped := runner.startTrackedJob(jobCallerShares, func() { shares.Run(ctx) })
	waitShares := func() { waitForJob(sharesStopped) }
	// exitAfterIntakes ends a process that started its intakes, its keyword fill, its counts loop,
	// its share loop and its merge-group cancel worker and will not serve: it cancels ctx and waits
	// for all five to stop, which releases the intakes' holds and the events the cancel worker left
	// waiting, and stops the rate publisher, whose final flush the deferred stop would have sent.
	// The deferred stops (stopIntakesOnExit, stopGitHubRate) do not run on os.Exit.
	exitAfterIntakes := func() {
		cancel()
		waitIntakes()
		waitFill()
		waitCounts()
		waitShares()
		waitCancel()
		state.stopGitHubRate()
		state.exitBoot()
	}
	state.announcer = announcer
	state.background = background
	state.routesHandler = routesHandler
	state.waitFill = waitFill
	state.waitCounts = waitCounts
	state.waitShares = waitShares
	state.exitAfterIntakes = exitAfterIntakes
}

func (state *startupState) serve() {
	ctx, cancel, database := state.ctx, state.cancel, state.database
	boot, routesHandler, met := state.boot, state.routesHandler, state.met
	natsClient, outboxPublisher, fileStore := state.natsClient, state.outboxPublisher, state.fileStore
	announcer, issuerHealth, signIn := state.announcer, state.issuerHealth, state.signIn
	exitAfterIntakes, leases, runner := state.exitAfterIntakes, state.leases, &state.runner
	documentService, appCtx := state.documentService, state.appCtx
	registered, ciInstance := &state.registered, state.ciInstance
	serving, background := state.serving, state.background
	waitIntakes, waitFill, waitCounts := state.waitIntakes, state.waitFill, state.waitCounts
	waitShares, waitCancel := state.waitShares, state.waitCancel
	outboxStopped := state.outboxStopped
	sweeper, reconciler := state.sweeper, state.reconciler
	gitHubReadCopy, reconcile := state.gitHubReadCopy, state.reconcile
	decisionStep := state.decisionStep
	// /healthz names each GitHub read this process runs, from the copy of the record
	// startGitHubLoops keeps. A loop this process did not start, for want of NATS or of the App's
	// private key, is a read it does not run.
	var reads *gitHubReads
	if gitHubReadCopy != nil {
		reads = &gitHubReads{recordCopy: gitHubReadCopy, runs: map[githubreads.Read]bool{
			githubreads.WebhookRedelivery:  sweeper != nil,
			githubreads.ArchitectureImport: appCtx.Architecture().HasApp(),
			githubreads.DeliveryReconcile:  reconcile != nil && reconcile.HasApp(),
			githubreads.CIReconcile:        reconciler != nil,
		}}
	}
	var release *readiness.Build
	if !boot.MigrateStep {
		release = &state.release
	}
	handler := dispatchHandler(routesHandler, met, database, release, clock.Deadline{}, natsHealth{client: natsClient, presence: state.presence}, outboxPublisher, fileStore, buildCommit, announcer,
		// kept for one release: decisions-step
		decisionStep,
		issuerHealth, reads)
	if !boot.MigrateStep {
		// Every route's request is timed into the request series as its line is written; the probes
		// and /metrics write no line, so neither they nor a scrape are timed.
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
			// A shutdown while admission waits stops a process that has served nothing.
			if state.signals.Err() != nil && errors.Is(err, context.Canceled) {
				waitIntakes()
				waitFill()
				waitCounts()
				waitShares()
				waitCancel()
				slog.Info("dispatch: stopped while waiting for admission to the registry of live server processes")
				return
			}
			slog.Error("dispatch: register this server process", "error", err)
			exitAfterIntakes()
		}
	}
	registration := state.registration
	// From here a reinstall that moves the schema refreshes this row before it closes the
	// document sockets; the refresh after it covers a reinstall that came after the registration
	// read the numbers and before the installer could reach the registration.
	registered.Store(registration)
	refreshRegistrySchema(ctx, registration)
	registerPoolMetrics(met, database.Pool, registration)
	// Each CI reconcile pass from here records its counts under this process's row.
	ciInstance.set(registration.ID)
	// The embedding queue starts only now, with this process's row live, and never before: it
	// embeds and drops only while its embedder's identity is the active one, which every process
	// decides from the live registry rows and, when no live row carries an identity, takes as its
	// own (embedqueue, active.go). A process that looked before it registered is in no live row,
	// so two processes booting at once with different embedders and no live carrier would each
	// find its own identity active and drop the other's vectors - and one the registration then
	// refused would exit having dropped them. Registered, every process that looks is a live
	// carrier of its own identity, so all of them keep the identity a live process carries or
	// take the same earliest-started carrier's. Nothing written while this process waited for
	// admission is missed: the rows those writes made pending stay so until a queue's scan claims
	// them, and a notification that arrived meanwhile waits in the wake's buffer of one
	// (pglisten.Hub.Wake).
	state.startEmbeddingQueue()
	// Timer that stays.
	runner.startJob(jobRegistryPrune, func() {
		processes.RunPrune(ctx, database.Pool, leases.jobs[jobRegistryPrune], boot.LeaseInterval)
	})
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
		// A step-on boot builds no search index before it is ready (openDatabase): where one is
		// missing, the background build starts now.
		state.startSearchIndexBuildOnceReady()
		// The fill's partition ensure and its retention are DDL and the fill's own work, which a
		// step-on process starts only once it is ready (startTextTreeFill).
		if !boot.TextTreeFillOff {
			state.startTextTreeFill()
		}
		// The meaning vector partitions and their indexes are DDL too (startMeaningVectorIndexBuild).
		state.startMeaningVectorIndexBuild()
		// The announcer's pass can make the delivery rank cutover's DDL too (startAnnouncer).
		state.startAnnouncer()
		// kept for one release: decisions-step
		if !boot.HoldDecisionsStep {
			// Timer that stays.
			runner.startJob(jobDecisionStep, func() { decisionStep.Run(ctx, decisionsStepInterval(boot)) })
		}
	}
	// Both modes have bound the listener now. In step-on, the gate also admits requests.
	var repairWorkers sync.WaitGroup
	startBootRepairs(ctx, &repairWorkers, runner, leases.jobs[jobBootRepairs], &bootRepairDeps{
		Deps: appCtx.APIDeps(), documents: documentService, people: state.people, canRevoke: signIn != nil,
		issueLeases: leases.jobs[jobIssueAskRepair], retry: boot.BootRepairRetry, leaseInterval: boot.LeaseInterval,
		repairParentStatuses: boot.MigrateStep,
	})
	slog.Info("dispatch: jobs", "jobs", strings.Join(runner.started, ", "))
	// The process can serve: the outbox, keyword fill and coverage counts begin.
	close(serving)
	// A step-on process runs no migration while it serves: `envoy-dispatch migrate` applied the
	// optional indexes with every other migration before readiness let this process in.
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
		}()
	}
	// The importer's flights outlive the ticker's context, so they are closed inside the
	// background wait: shutdown runs it before waitUntilIdle and pool.Close, and a sync still
	// fetching then would write into a closing pool. The keyword fill is waited for here too, so
	// its hold is released before the pool closes, and so is the coverage counts loop, whose
	// statement in flight rolls back through the pool, and the share loop. The merge-group cancel
	// worker releases through the pool the events it left waiting before the pool closes.
	waitBackground := func() {
		background.Wait()
		repairWorkers.Wait()
		appCtx.Architecture().Close()
		waitFill()
		waitCounts()
		waitShares()
		waitCancel()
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
		// os.Exit skips main's deferred stop of the rate publisher: stop it here, within the exit
		// deadline, so the calls of the drain and the last minute reach their messages.
		state.stopGitHubRate()
		os.Exit(1)
	}
}

// startEmbeddingQueue logs a configured embedder's launch on the boot goroutine, so its order
// against registration does not depend on when the queue goroutine runs.
//
// embedqueue.Run no-ops when its own Deps.Embedder is nil, so every process whose roles run the
// queue starts it: the queue keeps coverage itself, so a later deploy that gives meaning
// search a place to embed needs no other wiring change and no person-run step to cover existing
// content. It gets a rate-limited wrapper around the same client api.Deps holds unwrapped
// (embedder, the Embedder option configureRuntime gives BuildAppContext): pacing only the queue's
// calls - never a live search request's own query embedding, which always goes straight through
// the unwrapped client - is what keeps saturating background work from taking live search down
// with it (embed.RateLimitedEmbedder's own doc comment has the AIMD mechanism and the headroom
// this leaves). Deps.Paced makes the wrapper and keeps it as the queue's pace, so the pace's
// wait renews the queue's claim on the rows it waits to embed, and a canary that meets an
// outage backs the pace off. A nil embedder (meaning search off) stays nil rather than becoming
// a non-nil wrapper around nothing, which embedqueue.Run's own nil check depends on.
func (state *startupState) startEmbeddingQueue() {
	if !state.runner.allows(jobEmbeddingQueue) {
		return
	}
	if state.embedder != nil {
		slog.Info("dispatch: starting embedding queue")
	}
	// Woken loop with a boot coverage pass, after registry admission.
	state.runner.startJob(jobEmbeddingQueue, func() {
		embedqueue.Run(state.ctx, embedqueue.Deps{Store: state.database, Embedder: state.embedder, Wake: state.wakes.embeddings}.Paced())
	})
}

const (
	// defaultListenPort is the port when DISPATCH_PORT is unset; listenAddress joins it to the host.
	defaultListenPort = "8766"
	// defaultEnvoyURL is the Envoy listener when ENVOY_URL is unset: this machine's.
	defaultEnvoyURL   = "http://127.0.0.1:9020"
	readHeaderTimeout = 10 * time.Second
	// idleTimeout is how long the server keeps an idle client connection open. An internal
	// Application Load Balancer keeps an idle connection to a backend for 600 seconds, a value
	// Google fixes, and asks for a backend idle timeout above it ("Backend HTTP keepalive timeout"
	// on Google's internal Application Load Balancer page): a server that closes first can close a
	// connection the balancer has just sent a request on, and that request fails with a 502. So
	// this is 650 seconds, above the balancer's 600 (conn_age_test.go holds it there).
	idleTimeout = 650 * time.Second
)

// listenDispatch adopts the socket passed by the supervisor or binds the configured address.
func listenDispatch(boot bootConfig) (net.Listener, error) {
	if boot.ListenSocket != nil {
		return listenfd.Adopt(*boot.ListenSocket)
	}
	return net.Listen("tcp", boot.ListenAddr)
}

// announcerStartLine is the line a process logs as it starts its announcer (startAnnouncer).
const announcerStartLine = "dispatch: starting the build announcer"

// deferredIndexBuildLine is the line a step-off process logs as it starts the deferred index build
// (store.MigrateDeferredIndexes) once it serves.
const deferredIndexBuildLine = "dispatch: applying the deferred index migrations"

// startAnnouncer starts the announcer (startup.Announcer.Run) on the process's context: a step-off
// boot once it has registered, a step-on process in serve once its readiness gate has opened. Once
// every live process serves this build, the announcer's pass makes the delivery rank cutover
// (api.DeliveryRankCutover), which alters a column's default: DDL that is the announcer's own
// work, which a step-on process starts only once it is ready. Nothing before the gate reads the
// announcer: /healthz, which reports its fleet commit, answers 503 until the gate opens.
func (state *startupState) startAnnouncer() {
	slog.Info(announcerStartLine)
	// Timer that stays.
	state.runner.startJob(jobStartupAnnouncer, func() { state.announcer.Run(state.ctx) })
}
