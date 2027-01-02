package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/callerrecord"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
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

// paneLegion is the installed legion that the tmux runtime, launchers, and pane-user probes use.
func Run(ctx context.Context, cfg config.Config, log *slog.Logger, listener net.Listener, release, paneLegion string, stopBegan func()) error {
	return run(ctx, cfg, log, overrides{listen: handed(listener), release: release, paneLegion: paneLegion, stopBegan: stopBegan})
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
		quota, err = listenGitHubQuota(o.quotaListen, address)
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
	gate := pg.Gate{Project: cfg.Project, Deposed: deposed(o, log)}
	var (
		st       *store.Store
		workflow *workflowRuntime
		listener net.Listener
		s        *supervision
	)
	abandonStart := func() {
		plan.beginStop()
		workflow.stopGatewayClassMarks()
		if s != nil {
			s.stop()
		}
		if listener != nil {
			listener.Close()
		}
		workflow.stop()
		if st != nil {
			st.Close()
		}
	}
	var openFault *fault.Error
	err = bootprobe.Run(pg.Track(ctx, pg.ClassBoot), "Postgres store", openRetry, log,
		readinessAttempt(func(attempt context.Context) error {
			var err error
			st, err = store.OpenGated(attempt, cfg.PostgresDSN, gate, o.storeTracer)
			openFault = fault.Postgres(fault.StoreOpen, err)
			return err
		}, openAttempt, func(error) bool { return openFault.Class == fault.Transient }))
	if err != nil {
		abandonStart()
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
	treelock.UseSerial(cfg.FactScope == config.FactScopeSerial)
	hold, err := takeProjectHold(ctx, st, cfg.Project, o, log)
	if err != nil {
		abandonStart()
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
			abandonStart()
			return err
		}
	}
	deadline, _ := boot.Deadline()
	remaining := time.Until(deadline)
	cancelBoot()
	if remaining <= 0 {
		abandonStart()
		return fmt.Errorf("pre-migration boot checks: %w", context.DeadlineExceeded)
	}
	stopOrFail := func(message string, err error) error {
		abandonStart()
		if ctx.Err() != nil {
			log.Info(message, "project", cfg.Project)
			return nil
		}
		return err
	}
	migrationCtx, cancelMigration := context.WithTimeout(pg.Track(ctx, pg.ClassBoot), migrationTimeout)
	applied, err := st.Migrate(migrationCtx)
	cancelMigration()
	if err != nil {
		return stopOrFail("legion daemon stopped during database migrations", err)
	}
	taking, cancelTake := context.WithTimeout(pg.Track(ctx, pg.ClassBoot), projectLockSpan)
	epoch, err := st.PG().TakeEpoch(taking)
	cancelTake()
	if err != nil {
		return stopOrFail("legion daemon stopped while it took its project's leader epoch", err)
	}
	log.Info("legion daemon took the leader epoch of its project", "project", cfg.Project, "epoch", epoch.Epoch, "previous", epoch.Previous)
	boot, cancelAfterMigration := context.WithTimeout(pg.Track(context.WithoutCancel(ctx), pg.ClassBoot), remaining)
	defer cancelAfterMigration()
	publication := installSelectedClaimPublication(st, cfg.Project, plan.project, plan.clock.Now, nil)
	if cfg.DispatchURL == "" {
		if err := store.Transact(boot, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return publication.records.DisableSelectedClaims(ctx, tx)
		}); err != nil {
			abandonStart()
			return err
		}
	}
	if err := st.RetireObsoleteWorkAtBoot(boot, cfg.Project, plan.clock.Now()); err != nil {
		abandonStart()
		return err
	}
	if err := st.PutTaskClaimsIntoTheirIssuesTree(boot, cfg.Project); err != nil {
		abandonStart()
		return err
	}
	if err := restoreParkedTaskEnds(boot, st.Pool(), log); err != nil {
		abandonStart()
		return err
	}
	ended, err := st.EndProjectReleasesAtBoot(boot, plan.project, time.Now().UTC())
	if err != nil {
		abandonStart()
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
	wakeClock := o.wakePaceClock
	if wakeClock == nil {
		wakeClock = plan.clock
	}
	if cfg.WorkerWakesPerMinute > 0 {
		jitter := rand.N[time.Duration]
		if o.noWakeJitter {
			jitter = nil
		}
		limiter := wakepace.New(cfg.WorkerWakesPerMinute, cfg.WorkerWakeBurst, jitter)
		wakeInterval = limiter.Interval()
		wakePacer = supervise.NewPacer(limiter, wakeClock)
	}
	refreshGate := supervise.NewRefreshGate(cfg.WorkerWakesPerMinute)
	planRole := planRoleOf(st)
	workflow, err = openWorkflow(ctx, cfg, st, runID, plan.project, settled.dispatch, plan.hookPrompts, plan.repositories, plan.installed, log, o.workflowTokens, o.githubAPI, wakePacer, o.release, plan.clock.Now, o.experimentSource, o.appCalls, plan.paneActs, quota, plan.beginStop)
	if err != nil {
		abandonStart()
		if ctx.Err() != nil {
			log.Info("legion daemon stopped while it opened its workflow (its GitHub Apps' logins and key proof, its boot's record, its repository backfill or the publications it queues)", "project", cfg.Project)
			return nil
		}
		return err
	}
	if wakePacer != nil {
		refresh := func() {
			if workflow != nil && workflow.life.Err() == nil {
				workflow.admission.RefreshCapacityAdmissions()
			}
		}
		wakePacer.UseCapacityHoldEvents(func(hold wakepace.CapacityHold) {
			log.Info(capacityHoldBeganLine, "project", cfg.Project, "until", hold.Until, "refusals", hold.Cause)
			refresh()
		}, func(hold wakepace.CapacityHold) {
			log.Info(capacityHoldExtendedLine, "project", cfg.Project, "until", hold.Until, "refusals", hold.Cause)
		}, func() {
			log.Info(capacityHoldEndedLine, "project", cfg.Project, "cause", "deadline")
			refresh()
		})
		log.Info(capacityHoldNoneAtStartLine, "project", cfg.Project)
		if restored, err := store.ReadOnly(boot, st.Pool(), "read the capacity refusals of the last minute", func(ctx context.Context, tx pgx.Tx) ([]wakepace.CapacityRefusal, error) {
			rows, err := tx.Query(ctx, `select claim_token, coalesce(record->'error'->>'code', ''), recorded_at
				from taskway_turn_ends where recorded_at > $1 order by recorded_at`, wakeClock.Now().Add(-time.Minute))
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			var refusals []wakepace.CapacityRefusal
			for rows.Next() {
				var token, code string
				var at time.Time
				if err := rows.Scan(&token, &code, &at); err != nil {
					return nil, err
				}
				refusals = append(refusals, wakepace.CapacityRefusal{Claim: token, Status: capacityStatus(code), At: at})
			}
			return refusals, rows.Err()
		}); err == nil {
			for _, refusal := range restored {
				wakePacer.ReportReceivedCapacityRefusal(refusal)
			}
		}
	}
	if workflow != nil {
		planRole = planRole.withRepositoryRoles(cfg.Project, cfg.Deployment(), workflow.repositoryRoleDefinitions())
		if cfg.RoleService {
			if plan.roleService, err = notify.NewRoleService(cfg.Project, workflow.conn.Load); err != nil {
				abandonStart()
				return fmt.Errorf("role_service: %w", err)
			}
		}
		hold.nameBoot(ctx, workflow.bootRecord)
		var cancelAfterMint context.CancelFunc
		boot, cancelAfterMint = bootBudget(ctx)
		defer cancelAfterMint()
		workflow.controllerFirstWake, workflow.idleTick = o.controllerFirstWake, o.idleTick
		workflow.outboxSweep, workflow.owedRest = o.outboxSweep, o.owedRest
		if o.retainedRelistAfter > 0 && workflow.retainedRelist != nil {
			workflow.retainedRelist.after = o.retainedRelistAfter
		}
		if o.readRetry != nil {
			reads := workflow.reads()
			reads.retry = *o.readRetry
			workflow.readBounds = &reads
		}
		if workflow.rateEvents != nil {
			workflow.rateEvents.firstTick = o.rateEventsFirstTick
		}
		if o.owedPasses != nil {
			o.owedPasses(workflow.owedPasses)
		}
		workflow.catchUpRetryDelay, workflow.catchUpRootTimeout = o.catchUpRetry, o.catchUpRootTimeout
		workflow.refreshClock = o.refreshClock
		workflow.controllerTicks = o.controllerTicks
		workflow.totalsClock, workflow.totalsRead, workflow.finalsWaitBegan = plan.totalsClock, o.totalsRead, o.finalsWaitBegan
		workflow.modelTotalsJoined = o.modelTotalsJoined
		workflow.taskConfirmedApplied, workflow.beforeAdmissionMove = o.taskConfirmedApplied, o.beforeAdmissionMove
		plan.identityAs = workflow.identityAs
		plan.knownIdentity = workflow.knownIdentity
		plan.repository, plan.launchRepository = workflow.issueRepository, workflow.issueLaunchRepository
		plan.currentRepository = workflow.currentRepository
		plan.recordedRepository = recordedRepositoryOf(workflow.recordedIssue)
		plan.enqueue = workflow.enqueueOutbox
		plan.ensureWorkspace = workflow.ensureWorkspace
		plan.provisionTask = workflow.provisionTask
		plan.prepareReview = workflow.ensureReviewObjects
		plan.roleFile, plan.controllerRoleFile = workflow.roleFiles.read, workflow.roleFiles.controller
		plan.repositoryRoles = workflow.roleFiles.definedRoles
		plan.controllerRepository, plan.controllerSkills = workflow.roleFiles.controllerRepository, workflow.roleFiles.controllerSkills
		plan.owner = workflow.owningArchitect
		plan.stepStands, plan.rootHears, plan.treeClosable = workflow.stepStands, workflow.rootHears, workflow.treeClosable
		plan.waitHolds, plan.waitTaskCurrent = workflow.waitHolds, workflow.waitTaskCurrent
		plan.lookHolds = workflow.lookHolds
		plan.retroWakeHolds, plan.retroAfterCloseHolds = workflow.retroWakeHolds, workflow.retroAfterCloseHolds
		plan.phaseRole = workflow.phaseRole
		plan.waitsOnChildren = workflow.waitsOnChildren
		plan.exitAwaits = workflow.exitAwaits
		plan.cacheRepositories = workflow.cacheRepositories
		plan.rootTask, plan.designNews, plan.taskText, plan.workingCopy = workflow.rootTask, workflow.designNews, workflow.taskText, workflow.workingCopy
		plan.retireBoundReports = workflow.retireBoundReports
		plan.readReportRetryStart = workflow.readReportRetryStart
		plan.reportTaskText = workflow.reportTaskText
		plan.taskConfirmed = workflow.taskConfirmed
		plan.recordStartFailure = workflow.startFailures.record
		plan.podTriesStopped = workflow.podTriesStopped
		if workflow.taskIssues != nil {
			plan.checkProcessStart = workflow.checkProcessStart
			plan.orderProcessStart = workflow.orderArchitectStart
			plan.taskStartDue = workflow.taskStartDue
		}
		plan.launchStarted = workflow.launchStarted
		plan.sessionLost, plan.sessionStoreFault = workflow.sessionLost, workflow.sessionStoreFault
		plan.claimWriteRefused = workflow.claimWriteRefused
		publishRecordStates(workflow, runID)
		workflow.stateRun = runID
		st.PublishWorkerEvents(workflow.queueWorkerEvent)
		st.QueueNewsLooks(workflow.queueNewsAgain)
		st.QueueStoppedSteps(workflow.queueStoppedStep)
		plan.workerEvent = workflow.enqueueWorkerEvent
		plan.workerEventsWith = workflow.writeWithWorkerEvents
		plan.workerPrompt = workflow.enqueueWorkerPrompt
		plan.workerRelease = cmp.Or(o.release, "(devel)")
		log.Info("legion daemon state events on", "project", cfg.Project, "run", runID, "schemaVersion", workflow.bootSchemaVersion)
		st.PublishRoleHolders(workflow.wakeRoleHolders)
		st.ReleaseLeftSessionClaims(workflow.wakeClaimRelease)
		plan.providerErrorRunReached = workflow.providerErrorRunReached
		plan.roleFailed = workflow.roleFailed
		pauses, err := newProjectPause(cfg, st, workflow, plan.clock, log, plan.pauseFlag)
		if err != nil {
			abandonStart()
			return err
		}
		workflow.pauses = pauses
		if plan.podFailures != nil {
			plan.podFailures.workflow.Store(workflow)
		}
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
	planRole = planRole.withOpenPlans(st)
	if cfg.Runtime.Name == "tmux" {
		var paneEnvPath string
		if block := cfg.Runtime.Tmux; block != nil {
			paneEnvPath = block.PaneEnv["PATH"]
		}
		bootPath, _ := envValue(environ, "PATH")
		if err := workerbin.Install(cfg.StateDir, o.paneLegion, cmp.Or(paneEnvPath, bootPath), plan.paneModes); err != nil {
			abandonStart()
			return err
		}
		if err := reconfigureCloneCredential(context.WithoutCancel(ctx), cfg, plan.tools, plan.paneActs, log); err != nil {
			abandonStart()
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
	listener, err = listen("tcp", address)
	if err != nil {
		abandonStart()
		return fmt.Errorf("listen on %s: %w", address, err)
	}

	var apps appauth.Source
	claimApps := roleApps(planRole)
	var pauses *projectPause
	claims, err := st.LiveClaims(boot, plan.project)
	if err != nil {
		abandonStart()
		return err
	}
	if err := prepareAgentRuns(boot, cfg, plan, st, claims, log); err != nil {
		abandonStart()
		return err
	}
	if wakePacer != nil && plan.agentRuns != nil {
		plan.agentRuns.useCapacityTurnEnds(func(receiveCtx context.Context, token claim.Token, ended shimwire.LauncherTurnEnded, received time.Time) (bool, error) {
			refusal := wakepace.CapacityRefusal{
				Claim: string(token), Status: capacityStatus(ended.End.Error.Code), At: received,
			}
			return st.SaveCapacityTurnEnd(receiveCtx, token, ended, received, func() {
				if ctx.Err() == nil {
					wakePacer.ReportReceivedCapacityRefusal(refusal)
				}
			})
		})
	}
	if workflow != nil {
		apps, pauses = workflow.apps, workflow.pauses
		claimApps.OutsideTask = workflow.outsideTaskLease
	}
	s, err = openSupervision(boot, cfg, log, *plan, st, claims, apps, claimApps, planRole, wakePacer, wakeInterval, refreshGate, pauses)
	if err != nil {
		abandonStart()
		return err
	}
	s.supervisor.keepOverMachines = o.keepOverMachines
	if workflow != nil {
		workflow.overSupervisor.Store(s.supervisor)
	}
	if o.bootSupervisor != nil {
		o.bootSupervisor(s.supervisor)
	}
	if plan.launchRounds != nil {
		plan.launchRounds.bind(s.roundPodEndsAtLaunch, s.recordLaunchTakes, s.tellLaunchTook)
	}
	if plan.probe != nil {
		report, err := plan.probe(ctx, s.runtime)
		if err != nil {
			abandonStart()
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
		workflow.taskIssues.beforeSnapshot = o.beforeTaskSnapshot
		if o.taskQueue != nil {
			o.taskQueue(workflow.taskIssues)
		}
		workflow.logCapabilities = func() { s.reportCapabilities() }
		workflow.renameAtBoot(pg.Track(ctx, pg.ClassBoot), s.runtime)
		workflow.noteRepositoryCachesOf(s.runtime)
		plan.nats.log(log, cfg.ScopedNATSIntake)
		probing := pg.Track(ctx, pg.ClassBoot)
		err := bootprobe.Run(probing, "connect Envoy NATS", readinessRetry, log,
			readinessAttempt(func(attempt context.Context) error {
				return workflow.connect(attempt, cfg, plan.nats)
			}, bootTimeoutOf(probing), plan.nats.credential.WaitsOut))
		if err == nil && plan.roleService != nil {
			err = plan.askRoleService(probing, cfg.EnvoyURL, st.Pool(), log)
		}
		marks, writesMarks := gatewayClassWriter(cfg, s.runtime)
		var callers *callerrecord.Keeper
		if err == nil {
			callers, err = callerRecordsOf(cfg, s.runtime, st, plan.callerRecords, log)
		}
		if (writesMarks || callers != nil) && err == nil {
			lane, endLane := context.WithCancel(ctx)
			defer endLane()
			context.AfterFunc(s.stopping, endLane)
			err = workflow.startGatewayClassLane(lane, marks, callers)
		}
		if err == nil {
			bound := o.admissionReconcileBound
			if bound == 0 {
				bound = admissionReconcileBound
			}
			err = workflow.admitAtBoot(probing, log, bound)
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
		if err != nil {
			abandonStart()
			if ctx.Err() != nil {
				log.Info("legion daemon stopped before its workflow dependencies were reachable", "project", cfg.Project)
				return nil
			}
			return err
		}
		log.Info("legion workflow boot stage", "stage", "admission")
		workflow.attach(s)
		if o.outboxNow != nil {
			workflow.outbox.now = o.outboxNow
		}
		st.PublishArchitectFailures(workflow.limits.LaunchFailures, workflow.queueArchitectFailure)
		if err := decideAgentRuns(ctx, *plan, s.supervisor, workflow, st); err != nil {
			abandonStart()
			return err
		}
		if o.bootAgentRuns != nil {
			o.bootAgentRuns(plan.agentRuns)
		}
		if o.supervising != nil {
			o.supervising(s.supervisor, func(ctx context.Context, source, eventID string, fact intake.Fact) (intake.Result, error) {
				return intake.ApplyFact(ctx, workflow.pool, source, eventID, fact,
					append([]intake.Handler{workflowcore.Completion(workflow.runner, eventID)}, workflow.handlers...)...)
			})
		}
		if o.workflowRecords != nil {
			o.workflowRecords(workflow.records)
		}
	}

	startedAt := time.Now().UTC()
	var bootID int64
	if workflow != nil {
		bootID = workflow.takeBoot()
	} else {
		if bootID, err = st.RecordBoot(boot, cfg.Project, startedAt); err != nil {
			abandonStart()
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
			if err := workflow.recoverReports(settling); err != nil {
				return err
			}
			if err := workflow.replayLaunches(settling, bootTimeoutOf(settling)); err != nil {
				return err
			}
			if err := workflow.replayTerminal(settling, s.claims, bootTimeoutOf(settling)); err != nil {
				return err
			}
			if err := workflow.recoverLateCounts(settling, bootTimeoutOf(settling)); err != nil {
				return err
			}
			return workflow.reconcileDesignNewsAtBoot(settling, bootTimeoutOf(settling))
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
			err = serve(ctx, cfg, st, startedAt, bootID, listener, s, *plan, workflow, quota)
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
	if wakePacer != nil {
		if hold, held := wakePacer.StopCapacityHold(); held {
			log.Info(capacityHoldEndedLine, "project", cfg.Project, "cause", "daemon stopped", "until", hold.Until)
		}
	}
	closeWorkflowConnections(workflow, log)

	stopErr := stampBoot(ctx, st, bootID)
	closeStore(st, log)
	log.Info("legion daemon stopped", "project", cfg.Project, "boot", bootID)

	return errors.Join(liveErr, stopErr)
}

const (
	capacityHoldBeganLine       = "provider capacity hold began"
	capacityHoldExtendedLine    = "provider capacity hold extended"
	capacityHoldEndedLine       = "provider capacity hold ended"
	capacityHoldNoneAtStartLine = "provider capacity: a daemon start holds nothing; a hold of the earlier process ended with it, and only refusals reported from now on can start one"
)

var cloneCredentialFixUpBound = 2 * time.Minute

func init() {
	programbound.Register(&cloneCredentialFixUpBound)
}
