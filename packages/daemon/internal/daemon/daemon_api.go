package daemon

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/issuelock"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"golang.org/x/sync/errgroup"
)

type servingLatch struct{ served atomic.Bool }

func (l *servingLatch) reach() { l.served.Store(true) }

func (l *servingLatch) serving() bool { return l.served.Load() }

func serve(ctx context.Context, cfg config.Config, st *store.Store, startedAt time.Time, bootID int64, listener net.Listener, s *supervision, p plan, workflow *workflowRuntime, quota *gitHubQuotaListener) error {
	records := record.Store(projectRecords{Store: record.NewStore(), project: cfg.Project})
	var handlers []intake.Handler
	var client dispatch.Client
	var tokens appauth.Source
	var grants *credential.Grants
	var claimReady func(supervise.Claim)
	var claimRegistered func(supervise.Claim)
	var handoffCompleted func(issue, task string)
	var roleHoldersChanged func(context.Context, supervise.Claim) error
	var prepare func(context.Context, intake.DispatchIssue) (intake.DispatchIssue, error)
	var unread func(string) bool
	var await func(repo, tree, child, parent string) bool
	var githubAPI string
	var consumerLag func(context.Context) []intake.ConsumerLag

	var stateRun string
	var catchUps *catchUpPacing
	var pauses api.PauseService
	var giveUps api.GiveUps
	var acceptance api.AcceptanceJudge
	var issueLocks *issuelock.Locks
	var claimTasks api.ClaimTaskReader
	var claimTaskWorkingCopy func(context.Context, supervise.Claim, string) (string, error)
	var taskDeliveryCheck func(context.Context, dispatch.TaskWorkflowClient, supervise.Claim, claim.TaskLaunch) error
	var completions workflowcore.CompletionRunner
	var workingCopyArg func(record.Issue, string) string
	var takeTask api.TaskTaker
	var repositoryRoles func(ctx context.Context, issue string, names []string) ([]stepplan.PlanRole, map[string]stepplan.Refusal, error)
	var wakeTaskIssue func(context.Context, string) error
	var taskRetryIssues func(context.Context, claim.Token) ([]string, error)
	var reconcilesTaskIssue func(string) bool
	var endStoppedTaskLaunch func(context.Context, claim.Token, claim.TaskLaunch, claim.TaskLaunchProof, int64, bool, uint64) error
	if workflow != nil {
		catchUps = workflow.catchUps
		records, handlers, client, tokens, grants = workflow.records, workflow.handlers, workflow.dispatch, workflow.apps, workflow.grants
		claimReady, prepare, unread, await = workflow.claimReady, workflow.prepareObserved, workflow.repositoryUnread, workflow.awaitRecovery
		handoffCompleted = func(issue, task string) {
			if workflow.taskIssues != nil && task == "" {
				workflow.readAdmittedTask(issue)
			}
		}
		if workflow.taskIssues == nil {
			claimRegistered = workflow.prepareReport
		} else {
			wakeTaskIssue = func(ctx context.Context, issue string) error {
				return workflow.wakeTaskIssue(ctx, issue, func() {})
			}
			taskRetryIssues, endStoppedTaskLaunch = st.TaskRetryIssues, st.EndStoppedTaskLaunch
			reconcilesTaskIssue = workflow.taskIssues.reconciles
		}
		roleHoldersChanged = workflow.roleHoldersChanged
		githubAPI = workflow.githubAPI
		consumerLag = workflow.consumers.Lag
		pauses = workflow.pauses.service
		replayRecords := workflow.consumers.Records()
		replayRecords.Held = workflow.admission.HoldsIssue
		replays, err := intake.NewGiveUps(replayRecords, workflow.handlers...)
		if err != nil {
			return fmt.Errorf("build the replay of the intake's give-ups: %w", err)
		}
		giveUps = replays
		stateRun = workflow.stateRun
		acceptance, issueLocks, completions = workflow.engine, workflow.issueLocks, workflow.runner
		claimTasks = workflow.engine
		claimTaskWorkingCopy = workflow.taskWorkingCopy
		taskDeliveryCheck = workflow.verifyTaskDeliveryPlacement
		workingCopyArg = workflow.engine.WorkingCopyArg
		repositoryRoles = workflow.repositoryRoleDefinitions()
		takeTask = s.taskTaker(workflow)
		workflow.outsideTaskFits = s.proveOutsideTaskCapability(workflow)
	}
	var keeper *controllerKeeper
	controllerLock := new(sync.Mutex)
	if cfg.ControllerLaunch == config.ControllerLaunchDaemon {
		keeper = newControllerKeeper(s.supervisor.ctx, s.supervisor, p.project, p.controllerRetry, s.log)
		keeper.release = p.release
		keeper.recordLaunchesIn(s.runtime, st)
		keeper.ticks = p.keeperTicks
		keeper.reads = p.launchReads
		keeper.opensByCommand(s, workflow, st, controllerLock)
	}

	releaser := newProjectReleaser(s, st, workflow)
	if p.carriedRelease != nil {
		carrying, endCarrying := bootBudget(ctx)
		err := releaser.carryOn(carrying, *p.carriedRelease, s.claims)
		endCarrying()
		if err != nil {
			return fmt.Errorf("go on with project release %d: %w", p.carriedRelease.ID, err)
		}
	}

	ready := &servingLatch{}
	state := stateSource(cfg, st, records, startedAt, s, p, catchUps, stateRun, workflow == nil)
	if pacer := s.supervisor.deps.WakePace.Pacer; pacer != nil {
		state.capacityHold = pacer.CapacityHold
	}
	if workflow != nil {
		state.flowReasons = workflow.flowReadingReasons
		state.flowVersion = workflow.flowSnapshotVersion
		state.childWaits = workflow.admission.SuppressImplicitChildWaits
		state.capacityHeld = func(since time.Time) int {
			_, _, pass := workflow.admission.OwedPasses()
			if pass.Ended.Before(since) {
				return 0
			}
			return pass.CapacityHeld
		}
	}
	var workerStream http.Handler
	tlsEnabled := cfg.APITLSRequested()
	if tlsEnabled {
		workerStream = s.stream
	}
	var agentRun func(claim.Token, uint64) bool
	if workflow != nil {
		agentRun = workflow.agentRunOrdered
	}
	var agentOrders api.AgentOrders
	if launcher, ok := s.supervisor.deps.Runtime.(taskway.Launcher); ok && s.agentRuns != nil {
		agentOrders = taskway.Orders{Runs: s.agentRuns, Launcher: launcher}
	}
	var deletePodOf func(ctx context.Context, issue, end string) (string, error)
	if deleter, ok := s.runtime.(runtime.IssuePodDeleter); ok {
		deletePodOf = deleter.DeleteIssuePod
	}
	server := api.NewServer(cfg.Bind, cfg.Port, api.Options{
		WorkerStream:         workerStream,
		DaemonURL:            cfg.DaemonURL,
		State:                state,
		ConsumerLag:          consumerLag,
		Intake:               giveUps,
		Ready:                ready.serving,
		Supervisor:           s.supervisor,
		AwaitStream:          s.awaitStream,
		PodUpdateRounds:      s.podUpdateRoundsView,
		RequestPodUpdate:     s.requestPodUpdate,
		DeleteIssuePod:       deletePodOf,
		BootTokens:           s.tokens,
		Project:              p.project,
		DispatchProject:      cfg.Project,
		OperatorToken:        p.operatorToken,
		StateToken:           p.stateToken,
		Controller:           st,
		Steps:                cfg.Gates.Steps(),
		Deployment:           cfg.Deployment(),
		RepositoryRoles:      repositoryRoles,
		ControllerRepository: p.controllerRepository,
		ControllerSkills:     p.controllerSkills,
		ControllerLaunched:   keeper != nil,
		ControllerLock:       controllerLock,
		ControllerRegistered: s.recorder.Registered,
		PluginRelaunchable:   p.pluginRelaunchable,
		NoPluginInstall:      noPluginInstallWithAdmission(cfg, s.plan.codexIssues),
		Backend:              cfg.BackendFor,
		AgentRun:             agentRun,
		AgentOrders:          agentOrders,
		Stopping:             s.stopping,
		Drained:              s.draining,
		Decisions:            s.decided,
		Log:                  s.log,
		Pool:                 st.Pool(),
		StateTransactions:    st.Pool(),
		Handlers:             handlers,
		PrepareRepository:    prepare,
		RepositoryUnread:     unread,
		AwaitRecovery:        await,
		Record:               records,
		Dispatch:             client,
		TakeTask:             takeTask,
		Tokens:               tokens,
		Served:               p.repositories.servesRepository,
		RepositoryRenames:    cfg.RepositoryRenames,
		Serving:              p.repositories.serving,
		LeakCheck:            cfg.LeakCheck,
		GitHubAPI:            githubAPI,
		Grants:               grants,
		Releaser:             s.supervisor.deps.Runtime,
		Trees:                codexOperatorTrees{TreeLifecycles: st, policy: s.plan.codexIssues},
		Experiments:          cfg.ExperimentsDeclared(),
		ClaimReady:           claimReadyHook(keeper, claimReady),
		ClaimRegistered:      claimRegistered,
		HandoffCompleted:     handoffCompleted,
		WorkingCopyArg:       workingCopyArg,
		PromptAgents:         promptAgents(p.roleReferences),
		CapabilityReported:   s.capabilityReported,
		RoleHoldersChanged:   roleHoldersChanged,
		ClaimActivity:        st,
		ProjectReleaseHolds:  p.release.held,
		ProjectRelease:       releaser,
		WakeTaskIssue:        wakeTaskIssue,
		TaskRetryIssues:      taskRetryIssues,
		ReconcilesTaskIssue:  reconcilesTaskIssue,
		EndStoppedTaskLaunch: endStoppedTaskLaunch,
		Acceptance:           acceptance,
		ClaimTasks:           claimTasks,
		ClaimTaskWorkingCopy: claimTaskWorkingCopy,
		TaskDeliveryCheck:    taskDeliveryCheck,
		Completions:          completions,
		IssueLocks:           issueLocks,
		Pause:                pauses,
		P0BoundConfigured:    cfg.AdmissionP0Bound,
	})

	group, serving := errgroup.WithContext(ctx)
	serverStarted := make(chan struct{})
	group.Go(func() error {
		close(serverStarted)
		var err error
		if tlsEnabled {
			err = server.ServeTLS(listener, cfg.TLSCertFile, cfg.TLSKeyFile)
		} else {
			err = server.Serve(listener)
		}
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("serve the API on %s: %w", server.Addr, err)
		}
		return nil
	})
	if quota != nil {
		quota.server.Handler = withKeptVolumeMetrics(quota.server.Handler, cfg.Project, keptVolumesOf(s.runtime))
		address := quota.listener.Addr().String()
		s.log.Info("github quota metrics listening", "address", address)
		group.Go(func() error {
			if err := quota.server.Serve(quota.listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
				return fmt.Errorf("serve GitHub quota metrics on %s: %w", address, err)
			}
			return nil
		})
		group.Go(func() error {
			<-s.stopping.Done()
			drain, cancel := context.WithDeadline(context.WithoutCancel(ctx), s.drainBy)
			defer cancel()
			err := quota.server.Shutdown(drain)
			if errors.Is(err, context.DeadlineExceeded) {
				_ = quota.server.Close()
				return nil
			}
			return err
		})
	}
	group.Go(func() error {
		select {
		case <-serverStarted:
		case <-serving.Done():
			return nil
		}
		if p.beforeServingLatched != nil {
			p.beforeServingLatched(serving)
		}
		ready.reach()
		return nil
	})
	group.Go(func() error {
		select {
		case <-serverStarted:
		case <-serving.Done():
			return nil
		}
		buildClaimIndexes(pg.Worker(serving, pg.ClassSupervise), st.BuildClaimIndexes, p.claimIndexRetry, s.log)
		return nil
	})
	group.Go(func() error {
		<-serving.Done()
		s.halt(context.Cause(serving))
		drain, cancel := context.WithDeadline(context.WithoutCancel(ctx), s.drainBy)
		defer cancel()
		err := server.Shutdown(drain)
		s.endDrain()
		if errors.Is(err, context.DeadlineExceeded) {
			s.log.Info("legion daemon stopped draining the API; the requests still in flight end with the stop", "project", cfg.Project)
			return nil
		}
		return err
	})
	stopRates := func() {}
	if workflow != nil {
		stopRates = workflow.startRateEvents(pg.Worker(serving, pg.ClassSupervise), func() time.Time { return s.stopBy })
		group.Go(func() error { return workflow.run(pg.Worker(serving, pg.ClassSupervise)) })
		group.Go(func() error {
			workflow.runBooted(pg.Worker(serving, pg.ClassSupervise), bootID)
			return nil
		})
	}
	if keeper != nil {
		group.Go(func() error {
			keeper.run(pg.Worker(serving, pg.ClassSupervise), p.orphanSweep)
			return nil
		})
	}
	group.Go(func() error {
		watchController(pg.Worker(serving, pg.ClassSupervise), st, cfg, p, s.log)
		return nil
	})
	err := group.Wait()
	stopRates()
	return err
}
