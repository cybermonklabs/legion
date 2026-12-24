package daemon

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"sync/atomic"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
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
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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
	var handoffCompleted func(issue, task string)
	var confirmReportedMerge func(context.Context, record.PullRequest, string, string) (bool, error)
	var roleHoldersChanged func(context.Context, supervise.Claim) error
	var prepare func(context.Context, intake.DispatchIssue) (intake.DispatchIssue, error)
	var unread func(string) bool
	var await func(repo, tree, child, parent string) bool
	var githubAPI string
	var consumerLag func(context.Context) []intake.ConsumerLag
	var streamPoint func(context.Context) (intake.StreamPoint, error)
	var architectStalls architectStallReader
	var stateRun string
	var catchUps *catchUpPacing
	var pauses api.PauseService
	var giveUps api.GiveUps
	var acceptance api.AcceptanceJudge
	var issueLocks *issuelock.Locks
	var claimTasks api.ClaimTaskReader
	var completions workflowcore.CompletionRunner
	var workingCopyArg func(record.Issue, string) string
	var repositoryRoles func(ctx context.Context, issue string, names []string) ([]stepplan.PlanRole, map[string]stepplan.Refusal, error)
	if workflow != nil {
		catchUps = workflow.catchUps
		records, handlers, client, tokens, grants = workflow.records, workflow.handlers, workflow.dispatch, workflow.apps, workflow.grants
		claimReady, prepare, unread, await = workflow.claimReady, workflow.prepareObserved, workflow.repositoryUnread, workflow.awaitRecovery
		handoffCompleted = workflow.handoffCompleted
		confirmReportedMerge = workflow.confirmReportedMerge
		roleHoldersChanged = workflow.roleHoldersChanged
		githubAPI = workflow.githubAPI
		consumerLag = workflow.consumers.Lag
		streamPoint = workflow.streamAt
		pauses = workflow.pauses.service
		architectStalls = workflow.admission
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
		workingCopyArg = workflow.engine.WorkingCopyArg
		repositoryRoles = workflow.repositoryRoleDefinitions()
	}
	var keeper *controllerKeeper
	if cfg.ControllerLaunch == config.ControllerLaunchDaemon {
		keeper = newControllerKeeper(s.supervisor.ctx, s.supervisor, p.project, p.controllerRetry, cfg.ControllerTurnBound, s.log)
		keeper.release = p.release
		keeper.recordLaunchesIn(s.runtime, st)
	}
	var issuePods runtime.IssuePodReader
	if reader, ok := s.runtime.(runtime.IssuePodReader); ok {
		issuePods = reader
	}
	visibility := newProjectVisibility(tokens, githubAPI, time.Now)
	ready := &servingLatch{}
	state := stateSource(cfg, st, records, startedAt, s, p, architectStalls, catchUps, stateRun)
	if workflow != nil {
		state.flowReasons = workflow.flowReadingReasons
		state.flowVersion = workflow.flowSnapshotVersion
	}
	var workerStream http.Handler
	tlsEnabled := cfg.APITLSRequested()
	if tlsEnabled {
		workerStream = s.stream
	}
	actorAttribution, attributionErr := newActorAttributionHandler(st, s.runtime, p.project, cfg.Project, tlsEnabled)
	if attributionErr != nil {
		return attributionErr
	}
	actorDiagnostics, _ := s.runtime.(api.ActorDiagnostics)
	server := api.NewServer(cfg.Bind, cfg.Port, api.Options{
		WorkerStream:            workerStream,
		ActorDiagnostics:        actorDiagnostics,
		ActorAttribution:        actorAttribution,
		State:                   state,
		ConsumerLag:             consumerLag,
		Intake:                  giveUps,
		CallerPod:               callerPodOf(s.runtime),
		CallerActor:             callerActorOf(s),
		Ready:                   ready.serving,
		Supervisor:              s.supervisor,
		AwaitStream:             s.awaitStream,
		StreamPoint:             streamPoint,
		PodUpdateRounds:         s.podUpdateRoundsView,
		RequestPodUpdate:        s.requestPodUpdate,
		BootTokens:              s.tokens,
		Project:                 p.project,
		DispatchProject:         cfg.Project,
		OperatorToken:           p.operatorToken,
		StateToken:              p.stateToken,
		Controller:              st,
		Steps:                   cfg.Gates.Steps(),
		Deployment:              cfg.Deployment(),
		RepositoryRoles:         repositoryRoles,
		ControllerRepository:    p.controllerRepository,
		ControllerSkills:        p.controllerSkills,
		ControllerLaunched:      keeper != nil,
		ControllerRegistered:    s.recorder.Registered,
		PluginRelaunchable:      p.pluginRelaunchable,
		NoPluginInstall:         noPluginInstall(cfg),
		Backend:                 cfg.BackendFor,
		Stopping:                s.stopping,
		Drained:                 s.draining,
		Decisions:               s.decided,
		Log:                     s.log,
		Pool:                    st.Pool(),
		StateTransactions:       st.Pool(),
		Handlers:                handlers,
		PrepareRepository:       prepare,
		RepositoryUnread:        unread,
		AwaitRecovery:           await,
		Record:                  records,
		Dispatch:                client,
		Tokens:                  tokens,
		RepositoryVisibility:    visibility.read,
		Served:                  p.repositories.servesRepository,
		RepositoryRenames:       cfg.RepositoryRenames,
		Serving:                 p.repositories.serving,
		GitHubAPI:               githubAPI,
		Grants:                  grants,
		Releaser:                s.supervisor.deps.Runtime,
		Trees:                   st,
		Experiments:             cfg.ExperimentsDeclared(),
		ClaimReady:              claimReadyHook(keeper, claimReady),
		HandoffCompleted:        handoffCompleted,
		ConfirmReportedMerge:    confirmReportedMerge,
		WorkingCopyArg:          workingCopyArg,
		PromptAgents:            promptAgents(p.roleReferences),
		CapabilityReported:      s.capabilityReported,
		RoleHoldersChanged:      roleHoldersChanged,
		ReleaseRecords:          st,
		ClaimActivity:           st,
		ProjectReleaseHolds:     p.release.held,
		ProjectRelease:          newProjectReleaser(s, st, workflow),
		GateRegistrationRead:    p.gateRegistrationRead,
		StatusWriteRead:         p.statusWriteRead,
		AfterSignOffStatusWrite: p.afterSignOffStatusWrite,
		Acceptance:              acceptance,
		ClaimTasks:              claimTasks,
		Completions:             completions,
		IssueLocks:              issueLocks,
		Pause:                   pauses,
		P0BoundConfigured:       cfg.AdmissionP0Bound,
		PodReleases:             st,
		IssuePods:               issuePods,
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
		report, cancel := context.WithTimeout(pg.Worker(serving, pg.ClassSupervise), strandedReportTimeout)
		defer cancel()
		if p.strandedReportContext != nil {
			report = p.strandedReportContext(report)
		}
		reportStranded(report, st, projectRecords{Store: record.NewStore(), project: cfg.Project}, cfg.Project, p.project, cfg.Gates.Steps(), p.clock.Now, s.log)
		if p.strandedReported != nil {
			p.strandedReported()
		}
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

func callerPodOf(rt runtime.Runtime) func(netip.Addr) (runtime.CallerPod, bool) {
	if pods, ok := rt.(*sandbox.Runtime); ok {
		return pods.PodAt
	}
	return nil
}
