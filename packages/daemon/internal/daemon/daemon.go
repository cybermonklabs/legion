// Package daemon runs one legion: it opens the store its configuration names, brings the schema
// forward, records the boot, supervises every role claim — the worker stream the shims dial, the
// runtime their processes run under, one machine per claim — serves the API, and stops in the
// order the durable record needs.
package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"os"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

const (
	migrationTimeout              = 10 * time.Minute
	admissionReconcileBound       = 5 * time.Minute
	storeOpenAttempt              = 10 * time.Second
	catchUpAttemptBound           = time.Hour
	stopBudget                    = 10 * time.Second
	natsCloseTimeout              = 2 * time.Second
	stampTimeout                  = 10 * time.Second
	storeCloseTimeout             = 2 * time.Second
	lockReleaseTimeout            = 2 * time.Second
	streamSocket                  = "worker-stream.sock"
	orphanSweepInterval           = time.Minute
	orphanGrace                   = 2 * time.Minute
	bootOrphanReconcileAttempts   = 3
	bootOrphanReconcileRetryDelay = 100 * time.Millisecond
	launchBackoffFirst            = 2 * time.Second
	busyBackoffFirst              = 250 * time.Millisecond
	cleanSessionStopBudget        = 5 * time.Second
)

var bootTimeout = 30 * time.Second

func init() {
	programbound.Register(&bootTimeout)
}

func bootCallBound(ctx context.Context) time.Duration {
	return bootTimeoutOf(ctx) - pg.CommitSettleBound
}

func bootOrphanReconcileBound(ctx context.Context) time.Duration { return bootTimeoutOf(ctx) }

type bootTimeoutKey struct{}

func withBootTimeout(ctx context.Context, budget time.Duration) context.Context {
	if budget <= 0 {
		return ctx
	}
	return context.WithValue(ctx, bootTimeoutKey{}, budget)
}

func bootTimeoutOf(ctx context.Context) time.Duration {
	if budget, ok := ctx.Value(bootTimeoutKey{}).(time.Duration); ok {
		return budget
	}
	return programbound.Of(&bootTimeout)
}

var storeOpenRetry = bootprobe.Retry{Initial: fault.Backoff(0), Max: fault.BackoffMost, Attempts: 10}

func storeOpenLongest(retry bootprobe.Retry, attempt time.Duration) time.Duration {
	longest := time.Duration(retry.Attempts) * attempt
	for transients := range retry.Attempts - 1 {
		longest += retry.Delay(transients)
	}
	return longest
}

// Run is the daemon. It refuses what it cannot run on before it touches anything — the
// configuration first, then, under tmux, the plugin gate, which holds the Oh My Pi plugin every
// pane will load to this daemon's contract, then the credential its Dispatch client presents
// (dispatchCredential) — then opens the store (trying again a connection error the next attempt
// can clear, and refusing by the host it could not reach), takes its project's hold (waiting for
// a live daemon of the project to let it go, and refusing by that daemon once the wait is spent:
// takeProjectHold), migrates, takes its API listener and its worker stream, builds the runtime
// (under kubernetes, once Agent Sandbox's install check passes), proves the worker image under
// kubernetes, records the boot (a daemon with the workflow records it earlier, below), supervises
// every claim the store holds, serves the API, and blocks until ctx is done. Then it stops: it
// stops checking its hold, says so, cancels the decisions it makes itself, drains the API and the
// decisions its routes asked for, ends the workflow and supervision, stamps the boot's end, closes
// the pool and lets its project's hold go, in that order, because the stamp needs the pool and
// the next daemon of the project waits on the hold. The waits before the stamp share one budget,
// which a boot that has not finished supervising its claims shares too (stopBudget).
//
// A daemon without the workflow records its boot once it is ready, after everything that can
// refuse: a boot it recorded is a boot that served, and a daemon whose port, socket, tmux,
// cluster, or image refused it never ran. A daemon with the workflow records its boot before it
// applies any fact, in one transaction with the reset after an earlier release's boot
// (workflowRuntime.recordBoot): after its GitHub Apps' key proof, and before its port, its
// supervision, the image probe and its readiness probes. A boot of it that one of those refuses,
// or that a signal ends there, keeps its row, stamped as it returns, and `daemon.boots` counts it.
//
// ctx decides one thing: how long the daemon serves. The boot's record and its stamp are the
// daemon's own bookkeeping. A daemon without the workflow records its boot on a context the
// shutdown did not cancel, so a signal that arrives once its store is open still leaves it a
// recorded, stamped boot, unless a step that waits on ctx (below) is still to come; a daemon with
// the workflow records its boot on ctx, so a signal before that record leaves it none. The stamp
// runs on a context the shutdown did not cancel on every return after the record (stampBoot): at
// the daemon's own stop, and, for a daemon with the workflow, at a return before it is ready
// (workflowRuntime.stampRecordedBoot), so a row with no end is a boot that never shut down. A
// signal that arrives while the plugin gate, the Dispatch credential's trade or read, the store's
// attempts to open, the tries of the project's hold, the GitHub Apps' logins and key proof, the
// image probe or the workflow's readiness probes wait ends the daemon there, cleanly: it has
// served nothing, and it records nothing beyond the boot a daemon with the workflow recorded
// after its key proof, which it stamps. Every return once the hold is taken lets it go before run
// returns (projectHold.release), so a daemon booted as soon as run returns takes it at once.
//
// listener, when not nil, is the API listener the daemon serves on in place of binding cfg's bind
// and port: the socket `legion start` inherited (LEGION_LISTEN_FD), which it checked names both.
// Run closes it once it stops serving, as it closes a listener it binds; a refusal before the
// listener is taken leaves it to the caller to close.
//
// release names the build the daemon runs in every request its Dispatch client makes
// (`legion-daemon/<release>`); empty names none.
func Run(ctx context.Context, cfg config.Config, log *slog.Logger, listener net.Listener, release string) error {
	return run(ctx, cfg, log, overrides{listen: handed(listener), release: release})
}

func handed(listener net.Listener) func(network, address string) (net.Listener, error) {
	if listener == nil {
		return nil
	}
	return func(string, string) (net.Listener, error) { return listener, nil }
}

func bootBudget(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(pg.Track(context.WithoutCancel(ctx), pg.ClassBoot), bootTimeoutOf(ctx))
}

func run(ctx context.Context, cfg config.Config, log *slog.Logger, o overrides) error {
	if log == nil {
		log = slog.Default()
	}
	ctx = withBootTimeout(ctx, o.bootTimeout)
	logConsumerNames(log, cfg.ConsumerNames)
	runID := uuid.NewString()
	plan, err := prepare(cfg, log, o)
	if err != nil {
		return err
	}
	environ := o.environment()
	var quota *gitHubQuotaListener
	if address, _ := envValue(environ, gitHubQuotaListenAddrVariable); address != "" {
		if cfg.DispatchURL == "" || o.workflowTokens != nil {
			return errors.New(gitHubQuotaListenAddrVariable + " needs the workflow's own GitHub counting transport")
		}
		quota, err = listenGitHubQuota(address)
		if err != nil {
			return err
		}
		defer quota.close()
	}
	logLeakCheck(log, cfg.LeakCheck)
	if cfg.Runtime.Name == "kubernetes" {
		logPlugins(log, plan.plugins, plan.pluginsSource)
		logProbeBudget(log, cfg)
	}
	if cfg.DispatchURL != "" {
		log.Info("legion workflow boot stage", "stage", "prompts")
	}
	if plan.gate != nil {
		if err := plan.gate(ctx); err != nil {
			if ctx.Err() != nil {
				log.Info("legion daemon stopped before its plugin gate passed", "project", cfg.Project)
				return nil
			}
			return err
		}
	}
	settled, err := settleCredentials(ctx, cfg, plan.secrets["ENVOY_TOKEN"], o.release, contractDeclarationEvery, func(name string) string {
		value, _ := envValue(environ, name)
		return value
	}, log)
	if err != nil {
		if ctx.Err() != nil {
			log.Info("legion daemon stopped before it settled its credentials", "project", cfg.Project)
			return nil
		}
		return err
	}
	plan.listener = settled.listener

	if plan.clusterCheck != nil {
		check, cancelCheck := context.WithTimeout(pg.Track(context.WithoutCancel(ctx), pg.ClassBoot), cmp.Or(o.clusterCheckBound, programbound.Of(&bootTimeout)))
		err := plan.clusterCheck(check)
		cancelCheck()
		if err != nil {
			return err
		}
	}

	openRetry := storeOpenRetry
	if o.storeOpenRetry != nil {
		openRetry = *o.storeOpenRetry
	}
	openAttempt := cmp.Or(o.storeOpenBound, storeOpenAttempt)
	log.Info("daemon: opening the store; a connection error that the next attempt can clear is tried again",
		"attempts", openRetry.Attempts, "attemptLimit", openAttempt.String(), "firstWait", openRetry.Initial.String(),
		"longestWait", openRetry.Max.String(), "longestTotal", storeOpenLongest(openRetry, openAttempt).String())
	var st *store.Store
	var openFault *fault.Error
	err = bootprobe.Run(pg.Track(ctx, pg.ClassBoot), "Postgres store", openRetry, log,
		readinessAttempt(func(attempt context.Context) error {
			var err error
			st, err = store.OpenTraced(attempt, cfg.PostgresDSN, o.storeTracer)
			openFault = fault.Postgres(fault.StoreOpen, err)
			return err
		}, openAttempt, func(error) bool { return openFault.Class == fault.Transient }))
	if err != nil {
		if st != nil {
			st.Close()
		}
		if ctx.Err() != nil {
			log.Info("legion daemon stopped before it opened its store", "project", cfg.Project)
			return nil
		}
		if openFault != nil {
			log.Error("daemon: could not open the store", "boundary", openFault.Boundary,
				"class", openFault.Class.String(), "code", openFault.Code, "error", err)
			return fmt.Errorf("%w [%s]", err, openFault.Label())
		}
		return err
	}
	st.Pool().UseProject(cfg.Project)
	treelock.UseSerial(cfg.FactScope == config.FactScopeSerial)
	hold, err := takeProjectHold(ctx, st, cfg.Project, o, log)
	if err != nil {
		st.Close()
		if ctx.Err() != nil {
			log.Info("legion daemon stopped while it waited for its project's hold", "project", cfg.Project)
			return nil
		}
		return err
	}
	defer hold.release(ctx)
	plan.projectHold = hold
	boot, cancelBoot := bootBudget(ctx)
	defer cancelBoot()
	if plan.claimsCheck != nil {
		if err := plan.claimsCheck(boot, st); err != nil {
			st.Close()
			return err
		}
	}
	deadline, _ := boot.Deadline()
	remaining := time.Until(deadline)
	cancelBoot()
	if remaining <= 0 {
		st.Close()
		return fmt.Errorf("pre-migration boot checks: %w", context.DeadlineExceeded)
	}
	migrationCtx, cancelMigration := context.WithTimeout(pg.Track(ctx, pg.ClassBoot), migrationTimeout)
	applied, err := st.Migrate(migrationCtx)
	cancelMigration()
	if err != nil {
		st.Close()
		if ctx.Err() != nil {
			log.Info("legion daemon stopped during database migrations", "project", cfg.Project)
			return nil
		}
		return err
	}
	boot, cancelAfterMigration := context.WithTimeout(pg.Track(context.WithoutCancel(ctx), pg.ClassBoot), remaining)
	defer cancelAfterMigration()
	if err := st.RetireMergeForwardAtBoot(boot, cfg.Project); err != nil {
		st.Close()
		return err
	}
	ended, err := st.EndProjectReleasesAtBoot(boot, plan.project, time.Now().UTC())
	if err != nil {
		st.Close()
		return err
	}
	if ended > 0 {
		log.Info("legion daemon: the boot ended the project releases an earlier process left; it starts the claims they stopped",
			"project", cfg.Project, "releases", ended)
	}
	if cfg.DispatchURL != "" {
		log.Info("legion workflow boot stage", "stage", "store")
	}
	var (
		wakePacer    *wakepace.Pacer
		wakeInterval time.Duration
	)
	if cfg.WorkerWakesPerMinute > 0 {
		jitter := rand.N[time.Duration]
		if o.noWakeJitter {
			jitter = nil
		}
		limiter := wakepace.New(cfg.WorkerWakesPerMinute, cfg.WorkerWakeBurst, jitter)
		wakeInterval = limiter.Interval()
		wakeClock := o.wakePaceClock
		if wakeClock == nil {
			wakeClock = plan.clock
		}
		wakePacer = supervise.NewPacer(limiter, wakeClock)
	}
	refreshGate := supervise.NewRefreshGate(cfg.WorkerWakesPerMinute)
	planRole := planRoleOf(st)
	claimApps := roleApps(planRole)
	workflow, err := openWorkflow(ctx, cfg, st, runID, plan.project, settled.dispatch, plan.hookPrompts, plan.repositories, plan.installed, log, o.workflowTokens, o.githubAPI, wakePacer, o.release, plan.clock.Now, o.experimentSource, o.appCalls, plan.paneActs, quota)
	if err != nil {
		st.Close()
		if ctx.Err() != nil {
			log.Info("legion daemon stopped while it opened its workflow (its GitHub Apps' logins and key proof, its boot's record, its repository backfill or the publications it queues)", "project", cfg.Project)
			return nil
		}
		return err
	}
	if workflow != nil {
		hold.nameBoot(ctx, workflow.bootRecord)
		var cancelAfterMint context.CancelFunc
		boot, cancelAfterMint = bootBudget(ctx)
		defer cancelAfterMint()
		workflow.controllerFirstWake, workflow.idleTick, workflow.mergeStateRetry, workflow.entrySweep = o.controllerFirstWake, o.idleTick, o.mergeStateRetry, o.entrySweep
		workflow.outboxSweep, workflow.owedRest = o.outboxSweep, o.owedRest
		if workflow.rateEvents != nil {
			workflow.rateEvents.firstTick = o.rateEventsFirstTick
		}
		if o.owedPasses != nil {
			o.owedPasses(workflow.owedPasses)
		}
		workflow.catchUpRetryDelay, workflow.catchUpRootTimeout = o.catchUpRetry, o.catchUpRootTimeout
		workflow.controllerTicks = o.controllerTicks
		workflow.keptSweepTicks = o.keptSweepTicks
		workflow.totalsClock, workflow.totalsRead, workflow.finalsWaitBegan = plan.totalsClock, o.totalsRead, o.finalsWaitBegan
		workflow.taskConfirmedApplied = o.taskConfirmedApplied
		plan.identityAs = workflow.identityAs
		plan.knownIdentity = workflow.knownIdentity
		plan.repository, plan.launchRepository = workflow.issueRepository, workflow.issueLaunchRepository
		plan.recordedRepository = recordedRepositoryOf(workflow.recordedIssue)
		plan.enqueue = workflow.enqueueOutbox
		plan.ensureWorkspace = workflow.ensureWorkspace
		plan.prepareReview, plan.reviewHead = workflow.ensureReviewObjects, workflow.reviewHead
		plan.firstMessageKeepEnds = workflow.firstMessageKeepEnds
		plan.reviewCommits = workflow.reviewCommits
		plan.roleFile, plan.controllerRoleFile = workflow.roleFiles.read, workflow.roleFiles.controller
		plan.repositoryRoles = workflow.roleFiles.definedRoles
		plan.controllerRepository, plan.controllerSkills = workflow.roleFiles.controllerRepository, workflow.roleFiles.controllerSkills
		plan.owner = workflow.owningArchitect
		plan.stepStands, plan.rootHears, plan.treeClosable = workflow.stepStands, workflow.rootHears, workflow.treeClosable
		plan.waitHolds, plan.waitTaskCurrent = workflow.waitHolds, workflow.waitTaskCurrent
		plan.lookHolds = workflow.lookHolds
		plan.retroWakeHolds, plan.retroAfterCloseHolds = workflow.retroWakeHolds, workflow.retroAfterCloseHolds
		plan.phaseRole = workflow.phaseRole
		plan.cacheRepositories = workflow.cacheRepositories
		plan.rootTask, plan.designNews, plan.taskText, plan.workingCopy = workflow.rootTask, workflow.designNews, workflow.taskText, workflow.workingCopy
		plan.taskConfirmed = workflow.taskConfirmed
		plan.recordStartFailure = workflow.startFailures.record
		plan.launchStarted = workflow.launchStarted
		plan.sessionLost, plan.sessionStoreFault = workflow.sessionLost, workflow.sessionStoreFault
		plan.claimWriteRefused = workflow.claimWriteRefused
		publishRecordStates(workflow, runID)
		workflow.stateRun = runID
		publishClaimStates(st, workflow, runID)
		st.PublishWorkerEvents(workflow.queueWorkerEvent)
		plan.workerEvent = workflow.enqueueWorkerEvent
		plan.workerPrompt = workflow.enqueueWorkerPrompt
		plan.workerRelease = cmp.Or(o.release, "(devel)")
		log.Info("legion daemon state events on", "project", cfg.Project, "run", runID, "schemaVersion", workflow.bootSchemaVersion)
		st.PublishRoleHolders(workflow.wakeRoleHolders)
		st.ReleaseLeftSessionClaims(workflow.wakeClaimRelease)
		plan.providerErrorRunReached = workflow.providerErrorRunReached
		pauses, err := newProjectPause(ctx, cfg, st, plan.project, workflow, plan.clock, log, plan.pauseFlag)
		if err != nil {
			workflow.stop()
			st.Close()
			return err
		}
		workflow.pauses = pauses
		if plan.memoryGuardKills != nil {
			plan.memoryGuardKills.bind(workflow.pool, workflow.handlers)
		}
		if plan.volumeReports != nil {
			plan.volumeReports.bind(workflow.pool, workflow.handlers)
		}
		if plan.launchMarks != nil {
			workflow.stopLaunchMarks = plan.launchMarks.bind(ctx, workflow.enqueueGatewayClass, log)
		}
	}
	if cfg.Runtime.Name == "tmux" {
		executable := o.paneLegion
		if executable == "" {
			executable, err = os.Executable()
			if err != nil {
				workflow.stop()
				st.Close()
				return fmt.Errorf("resolve this daemon's executable for the pane legion launcher: %w", err)
			}
		}
		var paneEnvPath string
		if block := cfg.Runtime.Tmux; block != nil {
			paneEnvPath = block.PaneEnv["PATH"]
		}
		bootPath, _ := envValue(environ, "PATH")
		if err := workerbin.Install(cfg.StateDir, executable, cmp.Or(paneEnvPath, bootPath), plan.paneModes); err != nil {
			workflow.stop()
			st.Close()
			return err
		}
		if err := reconfigureCloneCredential(context.WithoutCancel(ctx), cfg, plan.tools, plan.paneActs, log); err != nil {
			workflow.stop()
			st.Close()
			return err
		}
		var cancelAfterFixUp context.CancelFunc
		boot, cancelAfterFixUp = bootBudget(ctx)
		defer cancelAfterFixUp()
		if workflow != nil {
			log.Info("legion workflow boot stage", "stage", "launcher")
		}
	}
	address := net.JoinHostPort(cfg.Bind, strconv.Itoa(cfg.Port))
	listen := net.Listen
	if o.listen != nil {
		listen = o.listen
	}
	listener, err := listen("tcp", address)
	if err != nil {
		workflow.stop()
		st.Close()
		return fmt.Errorf("listen on %s: %w", address, err)
	}

	var apps appauth.Source
	var pauses *projectPause
	if workflow != nil {
		apps, pauses = workflow.apps, workflow.pauses
	}
	s, err := openSupervision(boot, cfg, log, plan, st, apps, claimApps, planRole, wakePacer, wakeInterval, refreshGate, pauses)
	if err != nil {
		listener.Close()
		workflow.stop()
		st.Close()
		return err
	}
	s.supervisor.keepRetiredMachines = o.keepRetiredMachines
	if o.bootSupervisor != nil {
		o.bootSupervisor(s.supervisor)
	}
	if plan.launchRounds != nil {
		plan.launchRounds.bind(s.roundPodEndsAtLaunch, s.recordLaunchTakes, s.tellLaunchTook, s.pauseStopCovers, s.recordPauseStopKept)
	}
	if plan.probe != nil {
		report, err := plan.probe(ctx, s.runtime)
		if err != nil {
			s.stop()
			listener.Close()
			workflow.stop()
			st.Close()
			if ctx.Err() != nil {
				log.Info("legion daemon stopped before its worker image passed its probe", "project", cfg.Project)
				return nil
			}
			return err
		}
		s.imageReport, s.probed = report, true
		var cancelAfterProbe context.CancelFunc
		boot, cancelAfterProbe = bootBudget(ctx)
		defer cancelAfterProbe()
	} else if plan.modelFallback != nil {
		s.imageReport.ModelFallback = plan.modelFallback(ctx)
		var cancelAfterModelFallback context.CancelFunc
		boot, cancelAfterModelFallback = bootBudget(ctx)
		defer cancelAfterModelFallback()
	}
	s.reportCapabilities()
	if workflow != nil {
		workflow.admission.ReportCapabilities(s.reportCapabilities)
		workflow.renameAtBoot(pg.Track(ctx, pg.ClassBoot), s.runtime)
		plan.nats.log(log)
		probing := pg.Track(ctx, pg.ClassBoot)
		opening, cancelOpening := context.WithTimeout(probing, bootTimeoutOf(probing))
		err := workflow.openUncountedRuns(opening)
		cancelOpening()
		if err == nil {
			repairing, cancelRepairing := context.WithTimeout(probing, bootTimeoutOf(probing))
			err = workflow.repairOpenChecks(repairing)
			cancelRepairing()
		}
		if err == nil {
			err = bootprobe.Run(probing, "connect Envoy NATS", readinessRetry, log,
				readinessAttempt(func(attempt context.Context) error {
					return workflow.connect(attempt, cfg, plan.nats)
				}, bootTimeoutOf(probing), plan.nats.credential.WaitsOut))
		}
		marks, writesMarks := gatewayClassWriter(cfg, s.runtime)
		if writesMarks && err == nil {
			lane, endLane := context.WithCancel(ctx)
			defer endLane()
			context.AfterFunc(s.stopping, endLane)
			err = workflow.startGatewayClassLane(lane, marks)
		}
		if err == nil {
			bound := o.admissionReconcileBound
			if bound == 0 {
				bound = admissionReconcileBound
			}
			err = bootprobe.Run(probing, "list Dispatch issues for admission", readinessRetry, log,
				readinessAttempt(workflow.reconcile, bound, dispatch.Unreachable))
		}
		if writesMarks && err == nil {
			err = bootprobe.Run(probing, "queue the gateway-class writes of the boot", readinessRetry, log,
				readinessAttempt(func(attempt context.Context) error {
					return workflow.queueGatewayClassBoot(attempt, marks)
				}, bootTimeoutOf(probing), func(error) bool { return true }))
		}
		if err == nil && o.holdCatchUp != nil {
			o.holdCatchUp(probing)
		}
		if err == nil {
			bound := o.catchUpAttemptBound
			if bound == 0 {
				bound = catchUpAttemptBound
			}
			err = bootprobe.Run(probing, "catch up the roots that run or wait on a person", readinessRetry, log,
				readinessAttempt(workflow.catchUpAttempt(probing), bound, dispatch.Unreachable))
		}
		if err == nil {
			bound := o.catchUpAttemptBound
			if bound == 0 {
				bound = catchUpAttemptBound
			}
			err = bootprobe.Run(probing, "catch up the check states the daemon missed", readinessRetry, log,
				readinessAttempt(workflow.checkStatesAttempt(probing), bound, dispatch.Unreachable))
		}
		if err == nil {
			repair, cancelRepair := context.WithTimeout(probing, bootTimeoutOf(probing))
			err = workflow.repairCutoverMergers(repair)
			cancelRepair()
		}
		if err != nil {
			workflow.stopGatewayClassMarks()
			s.stop()
			listener.Close()
			workflow.stop()
			st.Close()
			if ctx.Err() != nil {
				log.Info("legion daemon stopped before its workflow dependencies were reachable", "project", cfg.Project)
				return nil
			}
			return err
		}
		log.Info("legion workflow boot stage", "stage", "admission")
		workflow.attach(s)
		if o.supervising != nil {
			o.supervising(s.supervisor, func(ctx context.Context, source, eventID string, fact intake.Fact) (intake.Result, error) {
				return intake.ApplyFact(ctx, workflow.pool, source, eventID, fact,
					append([]intake.Handler{workflowcore.Completion(workflow.runner, eventID)}, workflow.handlers...)...)
			})
		}
	}

	startedAt := time.Now().UTC()
	var bootID int64
	if workflow != nil {
		bootID = workflow.takeBoot()
	} else {
		if bootID, err = st.RecordBoot(boot, cfg.Project, startedAt); err != nil {
			s.stop()
			listener.Close()
			st.Close()
			return err
		}
		hold.nameBoot(ctx, bootID)
	}
	if wakePacer != nil {
		wakePacer.SetBoot(bootID)
	}
	starting, endStarting := context.WithCancel(pg.Track(context.WithoutCancel(ctx), pg.ClassBoot))
	defer endStarting()
	halting := context.AfterFunc(ctx, func() {
		s.halt(context.Cause(ctx))
		endStarting()
	})
	defer halting()
	failed := make(chan error, 1)
	lived := make(chan error, 1)
	var settle func() error
	if workflow != nil {
		settle = func() error {
			settling := pg.Track(ctx, pg.ClassBoot)
			restoring, cancelRestoring := plan.heldCatchUpsRestore(settling)
			err := workflow.catchUps.restore(restoring, workflow.records, cfg.Project)
			cancelRestoring()
			if err != nil {
				return err
			}
			if err := workflow.replayLaunches(settling, bootTimeoutOf(settling)); err != nil {
				return err
			}
			if err := workflow.replayTerminal(settling, s.claims, bootTimeoutOf(settling)); err != nil {
				return err
			}
			return workflow.recoverLateCounts(settling, bootTimeoutOf(settling))
		}
	}
	go func() {
		err := s.start(starting, settle)
		switch {
		case ctx.Err() != nil:
			log.Info("legion daemon stopped its boot short", "project", cfg.Project, "boot", bootID, "error", err)
			err = nil
			listener.Close()
		case err == nil:
			log.Info("legion daemon started",
				"project", cfg.Project,
				"address", listener.Addr().String(),
				"workerStream", s.stream.Addr(),
				"runtime", cfg.Runtime.Name,
				"admissionCap", cfg.AdmissionCap,
				"migrationsApplied", applied,
				"claims", s.supervisor.count(),
				"boot", bootID,
			)
			if workflow != nil {
				log.Info("legion workflow boot stage", "stage", "api")
			}
			err = serve(ctx, cfg, st, startedAt, bootID, listener, s, plan, workflow, quota)
			if err != nil {
				s.halt(err)
			}
		default:
			failed <- err
			s.halt(err)
			listener.Close()
		}
		workflow.stopGatewayClassMarks()
		s.stop()
		workflow.stop()
		lived <- err
	}()
	liveErr := s.awaitStop(lived, failed, bootID)
	closeWorkflowConnections(workflow, log)

	stopErr := stampBoot(ctx, st, bootID)
	closeStore(st, log)
	log.Info("legion daemon stopped", "project", cfg.Project, "boot", bootID)

	return errors.Join(liveErr, stopErr)
}

var cloneCredentialFixUpBound = 2 * time.Minute

func init() {
	programbound.Register(&cloneCredentialFixUpBound)
}
