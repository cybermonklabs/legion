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

// servingLatch is the one-way latch GET /readyz answers from (api.Options.Ready): false while the
// boot runs, true from the moment the daemon serves — its pod runtime built and its launcher
// acceptor installed (openSupervision, sandboxRuntime's SetLauncherResolver), and the goroutine
// that runs the API's server.Serve begun (serve) — and never false again of itself. Only the
// daemon's stop makes it 503 once more, which the API server knows for itself
// (api.Options.Stopping).
//
// It reports the boot and nothing else: not the pool, not the database and not the load. The
// daemon's Kubernetes Service carries the API port and the worker stream's port under one
// selector, so a probe that failed while the daemon was busy would take the worker stream out of
// the Service while every pod's launcher was trying to reach it, and the deployment runs one
// replica with the Recreate strategy, so no second pod answers in its place. It is a readiness
// probe and never a liveness probe.
type servingLatch struct{ served atomic.Bool }

// reach marks the daemon serving. serve is the only caller: nothing else sets the latch, and
// nothing clears it.
func (l *servingLatch) reach() { l.served.Store(true) }

// serving reports whether the daemon has reached serving; this is what api.Options.Ready reads,
// on whatever goroutine a probe's request runs on.
func (l *servingLatch) serving() bool { return l.served.Load() }

// serve runs the API on the listener the daemon already took until ctx is done or the server
// fails, and returns once it is closed: one goroutine serves, the other shuts down, and the
// shutdown runs on a context of its own so a cancelled ctx still drains the connections it has.
// The moment serving ends is the moment the daemon's stop begins: it halts supervision before
// anything waits — the workflow's outbox and the controller keeper would otherwise wait on a
// machine whose relaunch holds it, and the stop on them — and then drains the API until drainBy,
// letting the decisions its routes asked for finish, and ends them when the drain does (endDrain).
func serve(ctx context.Context, cfg config.Config, st *store.Store, startedAt time.Time, bootID int64, listener net.Listener, s *supervision, p plan, workflow *workflowRuntime, quota *gitHubQuotaListener) error {
	// A daemon with no workflow reads the records through the project's scope as one with it does
	// (projectRecords), with no lane to wake.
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
	// The pause service exists only with the workflow, which run builds it with (projectPause): a
	// daemon without one leaves pauses the nil interface, which the API reads as no pause service
	// and answers every pause and resume PAUSE_UNAVAILABLE.
	var pauses api.PauseService
	// The replay and the discard of the intake's give-ups, which a daemon with no workflow runs
	// no intake for: the API answers their routes 503 then. It is left a nil interface rather than
	// a nil *intake.GiveUps, which the API would read as an intake.
	var giveUps api.GiveUps
	// The workflow's engine judges sign_off and close_root before either writes its status in
	// Dispatch; a daemon without one leaves it the nil interface, which judges nothing. The
	// issue locks are the workflow's own (workflowRuntime.issueLocks), which its outbox and its
	// status repair share with those two routes; a daemon without a workflow has no other writer
	// of an issue's status to coordinate with, and the server takes a set of its own.
	var acceptance api.AcceptanceJudge
	var issueLocks *issuelock.Locks
	// The workflow's engine answers the half of a claim's ask for its task that the record holds
	// (api.ClaimTaskReader); a daemon without one leaves it the nil interface, which answers those
	// claims no task.
	var claimTasks api.ClaimTaskReader
	// The workflow core's runner decides a phase worker's completion; a daemon without a workflow
	// applies it through the handlers alone.
	var completions workflowcore.CompletionRunner
	// The working copy a completion's remedy names is the one the engine's task text names
	// (workflow.Engine.WorkingCopyArg); a daemon without a workflow names the issue's for every
	// branch.
	var workingCopyArg func(record.Issue, string) string
	// register_plan reads the roles an issue's repository defines through the workflow's reader of
	// role files, for each name the plan in force holds no role of a role file for (register_plan
	// pins those); a daemon with no workflow records no issue's repository and reads none.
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
		// A replay applies a stored message through the handlers a live delivery runs, on the
		// consumers' pool and spec, so it is judged as the same message delivered now would be. A
		// replay of an issue admission holds a newer row of waits for the release (HoldsIssue).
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
	// Under `controller: daemon` the keeper launches and keeps the project's controller, and takes
	// its ready. The liveness sweep runs beside it under either mode, never behind it.
	var keeper *controllerKeeper
	if cfg.ControllerLaunch == config.ControllerLaunchDaemon {
		keeper = newControllerKeeper(s.supervisor.ctx, s.supervisor, p.project, p.controllerRetry, cfg.ControllerTurnBound, s.log)
		keeper.release = p.release
		keeper.recordLaunchesIn(s.runtime, st)
	}
	// The runtime's read of which pod an issue's Sandbox holds now, which the confirmation of an
	// issue pod's release holds the requested pod to (api.Options.IssuePods). A runtime that runs no
	// issue pods leaves it the nil interface, and the API refuses every such confirmation.
	var issuePods runtime.IssuePodReader
	if reader, ok := s.runtime.(runtime.IssuePodReader); ok {
		issuePods = reader
	}
	// The readiness latch the API's /readyz answers from. It is built here, unset: by the time
	// this runs the runtime is built and the launcher acceptor installed, and what is left of the
	// boot is the server goroutine below.
	visibility := newProjectVisibility(tokens, githubAPI, time.Now)
	ready := &servingLatch{}
	server := api.NewServer(cfg.Bind, cfg.Port, api.Options{
		State:                stateSource(cfg, st, records, startedAt, s, p, architectStalls, catchUps, stateRun),
		ConsumerLag:          consumerLag,
		Intake:               giveUps,
		CallerPod:            callerPodOf(s.runtime),
		Ready:                ready.serving,
		Supervisor:           s.supervisor,
		AwaitStream:          s.awaitStream,
		StreamPoint:          streamPoint,
		PodUpdateRounds:      s.podUpdateRoundsView,
		RequestPodUpdate:     s.requestPodUpdate,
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
		PluginRelaunchable:   p.pluginRelaunchable,
		NoPluginInstall:      noPluginInstall(cfg),
		Backend:              cfg.BackendFor,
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
		Tokens:               tokens,
		RepositoryVisibility: visibility.read,
		Served:               p.repositories.servesRepository,
		RepositoryRenames:    cfg.RepositoryRenames,
		Serving:              p.repositories.serving,
		GitHubAPI:            githubAPI,
		Grants:               grants,
		Releaser:             s.supervisor.deps.Runtime,
		Trees:                st,
		Experiments:          cfg.ExperimentsDeclared(),
		ClaimReady:           claimReadyHook(keeper, claimReady),
		HandoffCompleted:     handoffCompleted,
		ConfirmReportedMerge: confirmReportedMerge,
		WorkingCopyArg:       workingCopyArg,
		PromptAgents:         promptAgents(p.roleReferences),
		CapabilityReported:   s.capabilityReported,
		RoleHoldersChanged:   roleHoldersChanged,
		ReleaseRecords:       st,
		ClaimActivity:        st,
		ProjectReleaseHolds:  p.release.held,
		ProjectRelease:       newProjectReleaser(s, st, workflow),
		// Three test seams alone (overrides.gateRegistrationRead, overrides.statusWriteRead,
		// overrides.afterSignOffStatusWrite); nil in production.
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
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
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
	// The daemon serves from the moment that goroutine has begun, which is what the latch
	// records. While the boot runs the API is not served at all, so /readyz gives no answer;
	// between that goroutine's start and the latch it answers 503, from here 200, and only the
	// stop makes it 503 again (api.Options.Stopping). The hook before the latch is the seam a test
	// holds it at.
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
	// The report is advisory: its transaction must never sit in the path from restored claims to a
	// serving API. Start it only after the server goroutine has begun and bound its store read; a
	// lock or unavailable connection is a report error, not a failed or unhealthy boot.
	group.Go(func() error {
		select {
		case <-serverStarted:
		case <-serving.Done():
			return nil
		}
		// The report runs beside every other goroutine of this group for as long as it takes, so
		// it reads under a hold mark of its own (pg.Worker) and its one
		// transaction refuses nothing but itself a second connection.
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
	// The indexes of claims build beside the serving API, on a connection of their own
	// (store.Store.BuildClaimIndexes), never in the boot: a build waits as long as the oldest
	// snapshot does, hours where one stays open, and the boot has 30 s.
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
			// The drain's bound is the stop's, not a failure: what still ran ends now (endDrain).
			s.log.Info("legion daemon stopped draining the API; the requests still in flight end with the stop", "project", cfg.Project)
			return nil
		}
		return err
	})
	stopRates := func() {}
	if workflow != nil {
		// The daemon's github_rate pass starts beside the workflow's loops and outlives serving:
		// it stops below, once the group has waited for the API's drain and those loops, so its
		// final messages count the calls they make while they end, and its stop ends by the stop
		// budget's end (stopBy).
		stopRates = workflow.startRateEvents(pg.Worker(serving, pg.ClassSupervise), func() time.Time { return s.stopBy })
		// The workflow's loops, the boot fact, the orphan keeper and the controller watch each run
		// for the life of the process beside the others, so each takes a hold mark of its own
		// (pg.Worker): a mark they shared would have one loop's open transaction
		// refuse the rest their first connection.
		group.Go(func() error { return workflow.run(pg.Worker(serving, pg.ClassSupervise)) })
		// The boot fact runs beside the already-started API server, so a slow census of claims
		// never delays /healthz. A failure while the
		// daemon serves is retried (runBooted); only the daemon's stop ends it unapplied.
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

// callerPodOf is rt's pod at an address when rt is the Sandbox runtime, the one runtime that runs
// pods, and nil under any other (api's Options.CallerPod).
func callerPodOf(rt runtime.Runtime) func(netip.Addr) (runtime.CallerPod, bool) {
	if pods, ok := rt.(*sandbox.Runtime); ok {
		return pods.PodAt
	}
	return nil
}
