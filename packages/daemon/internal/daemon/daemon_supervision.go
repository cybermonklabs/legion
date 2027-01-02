package daemon

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/legion/daemon/internal/agenthistory"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fleetalert"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

type supervision struct {
	cfg                     config.Config
	log                     *slog.Logger
	plan                    plan
	stream                  *stream.Listener
	runtime                 runtime.Runtime
	supervisor              *supervisor
	tokens                  *api.BootTokens
	claims                  []supervise.Claim
	releaseStopped          *releaseStoppedClaims
	alerts                  *fleetalert.Writer
	refreshGate             supervise.RefreshAdmitter
	planRole                planRoleReader
	agentRuns               *taskway.Registry
	recorder                agenthistory.Recorder
	restoreRegistry         func(context.Context)
	afterRefreshAdmit       func(claim.Token, *supervise.RefreshCredit)
	pauses                  *projectPause
	imageReport             bootprobe.ImageReport
	probed                  bool
	cacheStatuses           func() []sandbox.CacheStatus
	reportMu                sync.Mutex
	reportedGaps            []string
	reports                 map[claim.Token]capabilities.Report
	podUpdateMu             sync.Mutex
	podUpdateOpenedAt       time.Time
	podUpdateOpened         map[string]podUpdateOpening
	podUpdateWalkOnce       sync.Once
	podUpdateWalk           chan struct{}
	podRoundRecordBound     time.Duration
	podUpdateRoundsMu       sync.Mutex
	podUpdateRounds         api.PodUpdateRounds
	podUpdateEndedMu        sync.Mutex
	podUpdateEnded          map[string]string
	podWaitHeldTold         map[string]podWaitHeld
	podUpdateBootMu         sync.Mutex
	podUpdateBootSwept      bool
	podUpdateBootRounds     map[string]bool
	podUpdateRestated       map[string]string
	podUpdateLaunchMu       sync.Mutex
	podUpdateLaunchReplaced map[string]*launchRound
	reportStore             capabilityReportStore
	finalKept               func(ctx context.Context, tx pgx.Tx) error
	olderPluginTasks        func(ctx context.Context, claims []supervise.Claim, floor int)

	cancel         context.CancelFunc
	confirmMu      sync.Mutex
	confirmClosed  bool
	draining       context.Context
	endDrain       context.CancelFunc
	decided        *api.RouteDecisions
	stopping       context.Context
	beginStop      context.CancelFunc
	stopBy         time.Time
	drainBy        time.Time
	haltOnce       sync.Once
	wg             sync.WaitGroup
	stopOnce       sync.Once
	sessionStops   *sessionStopsInFlight
	endConfirming  context.CancelFunc
	reviewRolePods *reviewRolePods
}

func shimAddress(bound, advertiseHost string) (string, error) {
	if advertiseHost == "" {
		return bound, nil
	}
	hostport, ok := strings.CutPrefix(bound, "tcp://")
	if !ok {
		return "", fmt.Errorf("advertise_host %s needs a tcp:// worker stream, and the listener bound %s", advertiseHost, bound)
	}
	_, port, err := net.SplitHostPort(hostport)
	if err != nil {
		return "", fmt.Errorf("advertise_host %s: the worker stream listener's address %s: %w", advertiseHost, bound, err)
	}
	return "tcp://" + net.JoinHostPort(advertiseHost, port), nil
}

// prepareAgentRuns takes the boot's one read of the live claims, which openSupervision takes too.
func prepareAgentRuns(ctx context.Context, cfg config.Config, p *plan, st *store.Store, claims []supervise.Claim, log *slog.Logger) error {
	p.agentRegistry, p.agentRuns, p.agentProgramOf = nil, nil, nil
	registry, runs := taskway.NewRegistry(), newTaskwayRuns()
	if err := restoreAgentRuns(ctx, st, claims, registry, runs); err != nil {
		return err
	}
	if err := p.taskEnds.restore(ctx, st, registry.Runs()); err != nil {
		return err
	}
	if len(cfg.ACPRoles) > 0 || len(registry.Runs()) != 0 {
		p.agentRegistry, p.agentRuns = registry, runs
		p.agentRuns.limits = callLimits(cfg)
		p.agentProgramOf = agentPrograms(cfg.ACPRole, cfg.BackendFor)
		if len(cfg.ACPRoles) > 0 {
			log.Info("taskway: the launcher runs the program of these roles, which read their task from Dispatch", "roles", cfg.ACPRoles)
		}
	}
	if p.setAgentRuns != nil {
		p.setAgentRuns(p.agentRuns)
	}
	return nil
}

func configuredByCommand(programOf func(claim.Role) string, c supervise.Claim) bool {
	return programOf != nil && programOf(c.ServedRole()) != ""
}

var _ = []taskway.Launcher{(*sandbox.Runtime)(nil), (*tmux.Runtime)(nil)}

func openSupervision(boot context.Context, cfg config.Config, log *slog.Logger, p plan, st *store.Store, claims []supervise.Claim, apps appauth.Source, claimApps appauth.RoleApps, planRole planRoleReader,
	pacer *wakepace.Pacer, interval time.Duration, refreshGate supervise.RefreshAdmitter, pauses *projectPause) (*supervision, error) {
	releaseStopped, err := readReleaseStoppedClaims(boot, st, p.project, claims, log)
	if err != nil {
		return nil, err
	}
	reports, err := st.CapabilityReports(boot)
	if err != nil {
		return nil, err
	}
	alerts, err := loadFleetAlerts(boot, log, st, cfg.Project)
	if err != nil {
		return nil, err
	}
	if p.fleetAlerts != nil {
		p.fleetAlerts(alerts)
	}

	p.codexIssues, err = readCodexIssuePolicy(boot, cfg, st.Pool())
	if err != nil {
		return nil, err
	}

	background := context.Background()
	supervising, cancel := context.WithCancel(background)
	draining, endDrain := context.WithCancel(background)
	tokens := api.NewBootTokens(st)
	sup := newSupervisor(supervising, st, p.project, cfg.Project, cfg.StateDir, log)
	tokens.Watch = sup.watchHarness
	tokens.Serving = sup.servingBoot
	tokens.WatchIncumbent = sup.watchIncumbent
	tokens.WithSocketClaim = st.WithSocketClaim
	tokens.Published = sup.publishedBoot
	sup.beforeDecision = p.beforeDecision
	sup.claimCall = p.claimCall
	hello := sup.helloResolver(tokens, cfg.WorkerRPCTimeout)
	listener, err := stream.Listen(draining, p.stream,
		hello, stream.Options{
			RPCTimeout: cfg.WorkerRPCTimeout, Log: log, Listen: p.streamListen, Modes: p.paneModes,
			AwaitHarness: sup.awaitingHarness,
			BindHello: func(ctx context.Context, boot string, owner claim.Token, generation uint64, disconnect func()) (func() bool, func(), *runtime.HelloPermit) {
				return tokens.BindHello(pg.Worker(ctx, pg.ClassSupervise), boot, owner, generation, disconnect)
			},
			RecordTaskScopeEnd:            sup.recordTaskScopeEnd,
			NegotiateModelTotalsOnConnect: true,
		})
	if err != nil {
		cancel()
		endDrain()
		return nil, err
	}
	sup.streamPassed = listener.Pass
	dial, err := shimAddress(listener.Addr(), cfg.AdvertiseHost)
	if err != nil {
		cancel()
		endDrain()
		return nil, err
	}
	cached := p.cacheRepositories
	if cached == nil {
		cached = func() []ghrepo.Repository { return nil }
	}
	agentRuns := p.agentRegistry
	if agentRuns != nil {
		if p.agentRuns != nil {
			p.agentRuns.serve(taskway.NewAgents(), agentRuns, sup.post, st, p.clock.Now, log)
			p.agentRuns.decidesClaims(sup.decideNow)
		}
	}
	rt, err := p.newRuntime(supervising, listener, dial, apps, claimApps, p.repository, st, cached, p.release.held)
	if err != nil {
		cancel()
		endDrain()
		return nil, fmt.Errorf("build the %s runtime: %w", cfg.Runtime.Name, err)
	}
	if panes, ok := rt.(*tmux.Runtime); ok {
		listener.SetLauncherResolver(panes.LauncherResolver(hello))
	}
	var sessionStops sessionStopsInFlight
	launches := launchSpecs(cfg, &p, log, !rt.ProvisionsWorkspaces(), launchVariants(st, cfg.ExperimentsDeclared(), cfg.StateDir), launchMergedHeads(rt, st, p.project), planRole)
	launches.runtime, launches.oldPods = rt, &sync.Map{}
	conns, specs := stagedSupervision(listener, launches, sup, log)
	if launcher, ok := rt.(taskway.Launcher); ok && agentRuns != nil {
		conns = taskway.Conns(conns, agentRuns, launcher)
	}
	gated := gateLaunch(tokens.Recording(recordingOwnerTold(st, record.NewStore())), p.release, p.checkLaunch)
	gated.codexIssues, gated.podTries = p.codexIssues, p.podTriesStopped
	sup.deps = supervise.Deps{
		Runtime:           rt,
		AllowHarnessBoot:  tokens.AllowHarnessBoot,
		Conns:             conns,
		SocketPermit:      listener.SocketPermit,
		WithSocketClaim:   st.WithSocketClaim,
		Store:             pruning(gated, runtime.SecretsDir(cfg.StateDir), log),
		CheckProcessStart: p.checkProcessStart,
		OrderProcessStart: p.orderProcessStart,
		Specs:             specs,
		AgentRun: func(token claim.Token, generation uint64) bool {
			if agentRuns == nil {
				return false
			}
			run, ordered := agentRuns.AgentRun(token)
			return ordered && run.Generation == generation
		},
		TaskByCommand:           taskByCommand(p.agentProgramOf, rt, p.agentRuns),
		WorkerEvent:             p.workerEvent,
		WorkerEventsWith:        p.workerEventsWith,
		WorkerPrompt:            p.workerPrompt,
		WorkerRelease:           p.workerRelease,
		RoleCommits:             roleCommits(cfg.Deployment(), planRole),
		CommentReviews:          cfg.Projects[cfg.Project].CommentReviews,
		Secrets:                 p.secretsEnroller,
		EnrollmentReceipt:       st.EnrollmentReceipt,
		Registrar:               p.secretsRegistrar,
		StepStands:              p.stepStands,
		RecordStartFailure:      p.recordStartFailure,
		WaitHolds:               p.waitHolds,
		WaitTaskCurrent:         p.waitTaskCurrent,
		LookHolds:               p.lookHolds,
		RetroWakeHolds:          p.retroWakeHolds,
		RetroAfterCloseHolds:    p.retroAfterCloseHolds,
		PhaseRole:               p.phaseRole,
		WaitsOnChildren:         p.waitsOnChildren,
		ExitAwaits:              p.exitAwaits,
		RootHears:               p.rootHears,
		RootTask:                p.rootTask,
		DesignNews:              p.designNews,
		TaskText:                p.taskText,
		ReportTaskText:          p.reportTaskText,
		TaskClaim:               st.HasTaskClaim,
		BeforeStartCut:          p.beforeStartCut,
		BeforeProcessStart:      p.beforeProcessStart,
		TaskStartDue:            p.taskStartDue,
		PodRoundWanted:          sup.wantPodRound,
		TaskProcessHeld:         st.TaskProcessHeld,
		TaskSessionOwed:         st.TaskSessionOwed,
		RetireBoundReports:      p.retireBoundReports,
		ReadReportRetryStart:    p.readReportRetryStart,
		WorkingCopy:             p.workingCopy,
		TreeClosable:            p.treeClosable,
		ClaimActivity:           st.ClaimActivity,
		LaunchStarted:           p.launchStarted,
		SessionLost:             p.sessionLost,
		SessionStoreFault:       p.sessionStoreFault,
		ProviderErrorRunReached: p.providerErrorRunReached,
		RoleFailed:              p.roleFailed,
		SessionGone:             cleanSessionStop(&sessionStops, cfg.EnvoyURL, p.listener, log),
		RoleHolder:              p.roleHolder(cfg.EnvoyURL, st.Pool(), log),
		Clock:                   p.clock,
		Log:                     log,
		ClaimWriteRefused:       p.claimWriteRefused,
		Worker:                  func(ctx context.Context) context.Context { return pg.Worker(ctx, pg.ClassSupervise) },
		BoundWrite:              pg.BoundAfterAcquire,
		Limits: supervise.Limits{
			LaunchFailures: cfg.LaunchFailureLimit,
			PromptFailures: cfg.PromptFailureLimit,
			PromptRetires:  cfg.PromptRetireLimit,
		},
		ControllerSessionMaxAge: cfg.ControllerSessionMaxAge,
		Timeouts: supervise.Timeouts{
			Boot:                  cfg.WorkerBootTimeout,
			RegistrationIntervals: cfg.WorkerBootRegistrationDeadlineIntervals,
			RPC:                   cfg.WorkerRPCTimeout,
			Probe:                 cfg.ProbeInterval,
			Stop:                  cfg.WorkerStopTimeout,
			LaunchBackoff:         launchBackoffFirst,
		},
		WakePace: supervise.WakePace{
			Pacer:    pacer,
			Interval: interval,
			Rate:     cfg.WorkerWakesPerMinute,
			Burst:    cfg.WorkerWakeBurst,
		},
		RefreshGate:         refreshGate,
		PodStarts:           podStarts(cfg, p.podStartClock, p.podLoadSettle),
		PluginContract:      api.DaemonAPIVersion(),
		PluginRelaunchable:  p.pluginRelaunchable,
		NoPluginInstall:     noPluginInstallWithAdmission(cfg, p.codexIssues),
		ProjectReleaseHolds: p.release.held,
		PodRoundYields:      p.taskEnds.waitsForOthers,
		PaneDataDirs:        paneDataDirs(rt, cfg),
		StopRow:             outboxStopRow(st),
		LiftStop:            st.LiftClaimStop,
	}
	if p.agentRuns != nil {
		sup.deps.TaskWorkerKeyReady = p.agentRuns.readsIssuesOf
	}
	recorder := registryRecorder(cfg, p, st, log)
	restoreRegistry := func(ctx context.Context) {
		// A session registered while the restore runs starts after this read, so no session the
		// restore dates at the read can rank above it.
		read := recorder
		readAt := read.Now()
		read.Now = func() time.Time { return readAt }
		read.Restore(ctx, p.project, append(everyClaimOf(ctx, st, p.project, log), controllerOfRecord(ctx, st, p.project, log)...))
	}
	sup.deps.Registered = recorder.Registered
	if runs := p.agentRuns; runs != nil {
		sup.deps.Registered = func(ctx context.Context, c supervise.Claim) {
			recorder.Registered(ctx, c)
			runs.sessionRegistered(c.Token)
		}
	}
	if pauses != nil {
		sup.deps.Paused, sup.deps.PausedController = pauses.service.Paused, pauses.service.ControllerPaused
		sup.deps.PauseStands, sup.deps.PauseLaunchOwed = pauses.pauseStands, pauses.launchOwed
		pauses.supervisor = sup
	}
	stopping, beginStop := context.WithCancel(background)
	supervisionOf := newSupervision(cfg, log, p, rt, sup, claims, reports)
	supervisionOf.stream, supervisionOf.tokens, supervisionOf.reportStore, supervisionOf.pauses = listener, tokens, st, pauses
	supervisionOf.agentRuns = agentRuns
	supervisionOf.alerts = alerts
	supervisionOf.refreshGate = refreshGate
	supervisionOf.releaseStopped = releaseStopped
	if releaseStopped != nil {
		releaseStopped.deliveryNow = p.releaseTiming.deliveryNow
	}
	supervisionOf.cancel, supervisionOf.draining, supervisionOf.endDrain, supervisionOf.decided = cancel, draining, endDrain, api.NewRouteDecisions()
	supervisionOf.stopping, supervisionOf.beginStop, supervisionOf.sessionStops = stopping, beginStop, &sessionStops
	supervisionOf.planRole, supervisionOf.recorder, supervisionOf.restoreRegistry = planRole, recorder, restoreRegistry
	if confirmed := p.taskConfirmed; confirmed != nil {
		confirming, endConfirming := context.WithCancel(background)
		supervisionOf.endConfirming = endConfirming
		sup.deps.TaskConfirmed = func(c supervise.Claim) {
			if c.Issue == "" || c.Role == claim.RoleController {
				return
			}
			supervisionOf.confirmMu.Lock()
			if !supervisionOf.confirmClosed && confirming.Err() == nil {
				supervisionOf.wg.Go(func() { confirmed(confirming, c) })
			}
			supervisionOf.confirmMu.Unlock()
		}
	}
	sup.deps.PromptAnswersReached = supervisionOf.promptAnswersReached
	supervisionOf.holdReviewDeliveries(sup)
	p.release.unmarked = sup.sendHeldTasks
	return supervisionOf, nil
}

func newSupervision(cfg config.Config, log *slog.Logger, p plan, rt runtime.Runtime, sup *supervisor, claims []supervise.Claim,
	reports []capabilities.Report) *supervision {
	return &supervision{
		cfg: cfg, log: log, plan: p, runtime: rt, supervisor: sup, claims: claims,
		reports: reportsOfClaims(reports, claims), cacheStatuses: repositoryCachesOf(rt),
		reviewRolePods: newReviewRolePods(rt, p.clock.Now, log),
	}
}

func (s *supervision) holdReviewDeliveries(sup *supervisor) {
	sup.deps.DeliveryWaits, sup.reviewHolds = s.reviewRolePods.waits, s.reviewRolePods
	sup.deps.DeliveryHoldEnds = func(c supervise.Claim, source string) {
		s.reviewRolePods.release(c.Issue, c.Token, source)
	}
}

func (p plan) claimCallBound(ctx context.Context) time.Duration {
	return cmp.Or(p.bootCall, bootCallBound(ctx))
}

const (
	heldCatchUpsRestoreCall  = "restore held catch-ups"
	pauseReadCall            = "pause read"
	holdRecordedSessionsCall = "hold recorded sessions"
	expeditePauseStopsCall   = "expedite pause stops"
	readControllerClaimCall  = "read controller claim"
	readControllerRecordCall = "read controller record"
	mintControllerCall       = "mint controller"
	readSessionConflictsCall = "read session conflicts"
)

func restoreWriteCall(token claim.Token) string { return "restore write " + string(token) }

func stopControllerCall(token claim.Token) string { return "stop controller " + string(token) }

func failConflictCall(token claim.Token) string { return "fail " + string(token) }

func (p plan) claimCall(parent context.Context, call string) (context.Context, context.CancelFunc) {
	clk := cmp.Or(p.bootClaimClock, clock.Real())
	began := clk.Now()
	deadline := began.Add(p.claimCallBound(parent))
	ctx, cancel := clk.WithDeadline(parent, deadline)
	if p.bootCallBegan != nil {
		if actual, ok := ctx.Deadline(); ok {
			deadline = actual
		}
		p.bootCallBegan(call, began, deadline)
	}
	return ctx, cancel
}

func (p plan) heldCatchUpsRestore(parent context.Context) (context.Context, context.CancelFunc) {
	began := p.bootCallMade()
	ctx, cancel := pg.BoundAfterAcquire(parent, replayAcquire, cmp.Or(p.bootCall, bootTimeoutOf(parent)))
	p.tellBootCall(ctx, heldCatchUpsRestoreCall, began)
	return ctx, cancel
}

func (p plan) bootCallMade() time.Time {
	if p.bootCallBegan == nil {
		return time.Time{}
	}
	return time.Now()
}

func (p plan) tellBootCall(ctx context.Context, call string, began time.Time) {
	if p.bootCallBegan == nil {
		return
	}
	deadline, _ := ctx.Deadline()
	p.bootCallBegan(call, began, deadline)
}

func (s *supervision) start(starting context.Context, settle func() error) error {
	var open store.Pause
	paused := false
	if s.pauses != nil {
		var err error
		reading, endReading := s.plan.claimCall(starting, pauseReadCall)
		open, paused, err = s.pauses.service.Load(reading)
		endReading()
		if err != nil {
			return fmt.Errorf("read whether the project is paused: %w", err)
		}
	}
	if err := s.holdRecordedSessions(starting); err != nil {
		return err
	}
	unfinished, err := s.supervisor.restore(starting, s.claims)
	if err != nil {
		return err
	}
	if paused {
		if err := s.pauses.askBootStops(starting, open, s.plan.claimCall); err != nil {
			return fmt.Errorf("ask the stops of pause %d: %w", open.ID, err)
		}
	}
	if s.cfg.ControllerLaunch != config.ControllerLaunchDaemon {
		if err := s.stopLaunchedController(starting); err != nil {
			return err
		}
		controller := claim.ControllerToken(s.plan.project)
		unfinished = slices.DeleteFunc(unfinished, func(token claim.Token) bool { return token == controller })
	}
	if err := s.failSessionConflicts(starting); err != nil {
		return err
	}
	pruneAllBut(runtime.SecretsDir(s.cfg.StateDir), s.claims, s.log)
	for _, token := range unfinished {
		m, ok := s.supervisor.Machine(token)
		if !ok {
			continue
		}
		if m.Published().Handoff != nil {
			continue
		}
		if _, err := s.recoverUnfinishedTaskProcess(starting, m, false); err != nil {
			s.log.Warn("recover the task process before orphan reconciliation", "claim", token, "error", err)
		}
	}
	reconciling, endReconciling := context.WithTimeout(starting, bootOrphanReconcileBound(starting))
	reconciled := s.reconcileBootOrphans(reconciling)
	endReconciling()
	if !reconciled {
		for _, token := range unfinished {
			s.log.Warn("supervise: unrecorded launch remains uncertain; not relaunching", "claim", token)
		}
	}
	if settle != nil {
		if err := settle(); err != nil {
			return err
		}
	}
	close(s.supervisor.restored)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		if s.restoreRegistry != nil {
			s.restoreRegistry(s.supervisor.ctx)
		}
		if mirror := s.recorder.Mirror; mirror != nil {
			mirror.Run(s.supervisor.ctx)
		}
	}()

	observations, err := s.runtime.Observe(s.supervisor.ctx)
	if err != nil {
		return fmt.Errorf("observe the runtime: %w", err)
	}
	s.wg.Add(3)
	go func() {
		defer s.wg.Done()
		for observation := range observations {
			s.supervisor.post(observation.Locator.Claim, supervise.RuntimeObservation{Observation: observation})
		}
	}()
	s.supervisor.pumping.Store(true)
	if s.plan.agentRuns != nil {
		s.plan.agentRuns.pumping()
	}
	go func() {
		defer s.wg.Done()
		s.pump()
	}()
	go func() {
		defer s.wg.Done()
		s.reconcileOrphans(pg.Worker(s.supervisor.ctx, pg.ClassSupervise))
	}()
	s.endPluginRounds(s.claims)
	s.raisePluginFloors(s.claims, bootTimeoutOf(s.supervisor.ctx))
	deaths := recordedDeaths(s.claims)
	s.refreshStalePlugins(s.supervisor.ctx, slices.DeleteFunc(slices.Clone(s.claims), func(c supervise.Claim) bool { return slices.Contains(deaths, c.Token) }), "boot")
	if len(deaths) > 0 {
		s.log.Info("supervise: the previous daemon found these claims' processes dead and their relaunches waiting; this boot raises each relaunch again, or retires a claim whose issue now waits on its open children and that works none of its running steps",
			"claims", len(deaths))
	}
	if len(unfinished) > 0 || len(deaths) > 0 {
		s.relaunchUnfinished(unfinished, deaths, reconciled)
	}
	return nil
}

// outboxStopRow takes, for a person's or the controller's stop, an id of its own from the outbox's sequence,
// past every id the sequence handed out before it: a start row at or below it was queued before the stop and
// does not start the stopped claim (supervise.Deps.StopRow, spec R36).
func outboxStopRow(st *store.Store) func(context.Context) (int64, error) {
	return func(ctx context.Context) (int64, error) {
		var row int64
		err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `select nextval(pg_get_serial_sequence('outbox', 'id')::regclass)`).Scan(&row)
		})
		return row, err
	}
}
