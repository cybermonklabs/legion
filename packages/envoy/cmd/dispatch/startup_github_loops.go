package main

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/githubrateevents"
	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/architecture"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	mergecancel "github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/sjawhar/envoy/internal/redact"
)

func (startup *startupState) startGitHubLoops() func() {
	stopCIPolling := func() {}
	stopRedelivery := func() {}
	ctx, database, appCfg := startup.ctx, startup.database, startup.appCfg
	boot, natsClient, gitHubCalls := startup.boot, startup.natsClient, startup.gitHubCalls
	appCtx, mergeWindow, attributor, broker := startup.appCtx, startup.mergeWindow, startup.attributor, startup.broker
	leases, wakes, runner := startup.leases, startup.wakes, &startup.runner
	gitHubReadsWake, windowRefreshWake := wakes.gitHubReads, wakes.windowRefresh
	mergeWindowWakes, mergeGroupCancelWake := wakes.mergeWindow, wakes.mergeGroupCancel
	var mergeGroupCancel *githubapp.CancelClient
	if runner.allows(jobMergeGroupCancel) {
		client, err := boot.mergeGroupCancelClient(ratelimit.New(database.Pool), gitHubCalls, startup.gitHubConditional)
		if err != nil {
			slog.Error("dispatch: build the merge-group cancel App client", "error", err)
			startup.exitBoot()
		}
		mergeGroupCancel = client
	}
	shownCancels := make([]string, len(boot.MergeGroupCancels))
	for i, entry := range boot.MergeGroupCancels {
		shownCancels[i] = entry.Repo + "/" + entry.Workflow
	}

	var cancelApp int64
	if mergeGroupCancel != nil {
		cancelApp = boot.CancelApp.ID
	}
	var primaryApp int64
	if appCfg != nil {
		primaryApp = appCfg.ID
	}
	rateScopes := newGitHubRateScopes(primaryApp, cancelApp)
	gitHubCalls.OnInstallation(rateScopes.see)

	var (
		recordGitHubRead githubreads.Recorder
		gitHubReadCopy   *githubreads.Copy
	)
	if appCfg != nil && runner.allows(jobGitHubReadsCopy) {
		attempts := githubreads.NewAttempts(database.Pool)
		recordGitHubRead = attempts.Record
		gitHubReadCopy = &githubreads.Copy{}
		runner.startJob(jobGitHubReadsCopy, func() { gitHubReadCopy.Run(ctx, attempts.All, gitHubReadsWake, slog.Default()) })
	}

	if startup.ciPollingAvailable && recordCIPollingJobs(runner) {
		pollCtx, cancel := context.WithCancel(ctx)
		stopped := make(chan struct{})
		var endWatch func(time.Time)
		go func() {
			defer close(stopped)
			endWatch = startup.runCIPolling(pollCtx, recordGitHubRead)
		}()
		stopCIPolling = func() {
			cancel()
			<-stopped
			if endWatch != nil {
				endWatch(startup.exitDeadline)
			}
		}
	}
	var mergeReadsStopped <-chan struct{}
	if runner.allows(jobMergeStateReads) {
		mergeReads, err := mergeStateLoop(natsClient, database, appCfg, boot.GitHubAPIBase, gitHubCalls, startup.gitHubConditional,
			githubapp.WithAppHolds(startup.appHolds))
		if err != nil {
			slog.Error("dispatch: open the merge-state reader", "error", err)
			startup.exitBoot()
		}
		if mergeReads != nil {
			slog.Info("dispatch: reading the merge state of pull requests with a subscribed session", "client_id", appCfg.ClientID)
			mergeReadsStopped = runner.startTrackedJob(jobMergeStateReads, func() { mergeReads.Run(ctx) })
		} else {
			slog.Info("dispatch: merge-state reads off: they need NATS and the GitHub App private key")
		}
	}
	switch {
	case !runner.allows(jobRedeliveryGate):
	case natsClient == nil:
		slog.Info("dispatch: webhook redelivery hold not carried and gate not kept: they need NATS")
	case appCfg == nil || appCfg.PEM == "":
		slog.Info("dispatch: webhook redelivery hold not carried and gate not kept: they need the GitHub App private key")
	default:
		carry := newHoldCarry(natsClient, ratelimit.New(database.Pool), boot.RedeliveryHook)
		carry.report = startup.appHoldReport
		if startup.appSightings != nil {
			carry.sightings = startup.appSightings
		}
		authority := redeliveryAuthority{hook: boot.RedeliveryHook, appID: primaryApp, limits: carry.limits, attempts: githubreads.NewAttempts(database.Pool),
			calls: newRedeliveryCallCounter(gitHubCalls, appCfg, carry.open), report: startup.appHoldReport}
		stop, err := serveRedelivery(ctx, natsClient, authority.handle)
		if err != nil {
			slog.Error("dispatch: start webhook redelivery hold and attempt service", "error", err)
			startup.exitBoot()
			return stopCIPolling
		}
		stopRedelivery = stop
		slog.Info("dispatch: carrying the webhook redelivery hold between the GitHub rate limits and the listener's bucket",
			"hook", boot.RedeliveryHook, "interval", holdCarryInterval)
		runner.startJob(jobRedeliveryHoldCarry, func() { duty.RunWoken(ctx, duty.WokenLoop{MinGap: holdCarryInterval, Pass: carry.pass}) })
		gate := newRedeliveryGate(leases.jobs[jobRedeliveryGate], carry)
		gate.start = startup.serving
		startup.redeliveryGate = gate.stopped
		runner.startJob(jobRedeliveryGate, func() { gate.run(ctx) })
	}
	if err := mergeBotNeedsAppKey(boot, appCfg); err != nil {
		slog.Error("dispatch: start the merge bot", "error", err)
		startup.exitBoot()
	}
	readGitHub := startup.deliveryGitHubReader()
	// One reader of the default branch's rules serves the window's reads, its judgment and the merge
	// bot, so they share its validators. readGitHub is the App's client where there is one.
	var branchRules *delivery.BranchRulesReader
	var judgeRules mergewindow.BranchRulesReader
	if readGitHub != nil {
		branchRules = delivery.NewBranchRulesReader(readGitHub, nil)
		judgeRules = branchRules
	}
	if readGitHub != nil && runner.allows(jobMergeWindowReconcile) {
		botRepos := mergeBotRepositories(boot.MergeBotModes, mergeWindow)
		window := delivery.NewWindowReconcile(database.Pool, readGitHub, cievents.StoreReader{Queryer: database.Pool}, mergeWindow, slog.Default()).
			WithLegacyCI(startup.windowReconcileRecords).WithVerdictApp(boot.VerdictAppID).
			WithHeads(attributor, broker).WithBranchRules(branchRules).
			WithEveryPullRequest(botRepos).WithGitHubReadiness(mergeWindow).WithRepositoryBranchRefresh(boot.ResultsGitHubRepository)
		if natsClient != nil && len(mergeWindow) > 0 {
			window = window.WithEventFeed(delivery.NewWindowEventFeed(natsClient))
		}
		runner.startJob(jobMergeWindowReconcile, func() {
			windowLeases := leases.jobs[jobMergeWindowReconcile]
			window.Run(ctx, windowLeases, windowLeases, windowLeases, windowRefreshWake, boot.LeaseInterval)
		})
	}
	startup.waitMergeBot = func() {}
	switch {
	case !runner.allows(jobMergeWindowReconcile):
	case readGitHub != nil && appCtx.GitHub() == nil && len(mergeWindow) > 0:
		evaluator := mergeWindowEvaluator(boot, database.Pool, readGitHub, primaryApp, mergeWindow, nil, attributor, appCtx.ConflictWorker(), judgeRules)
		evaluator.ReadOnly = true
		evaluator.ContentsTokens = boot.MergeWindowContentsTokens
		evaluator.Events = appCtx.APIDeps().Events
		slog.Info("dispatch: merge window on with broker-backed reads", "repository", boot.ResultsGitHubRepository,
			"worker", redact.URL(boot.MergeWindowWorkerURL))
		runner.startJob(jobMergeWindow, func() {
			mergewindow.Run(ctx, evaluator, leases.jobs[jobMergeWindow], mergeWindowWakes...)
		})
	case len(mergeWindow) > 0:
		worker := appCtx.ConflictWorker()
		broker, err := openBroker(boot, slog.Default())
		if err != nil {
			slog.Error("dispatch: open the session at the secrets broker", "error", err)
			startup.exitBoot()
		}
		writeOptions := []githubapp.Option{githubapp.WithLimits(ratelimit.New(database.Pool)), githubapp.WithRateCounter(gitHubCalls),
			githubapp.WithConditionalReads(startup.gitHubConditional), githubapp.WithAppHolds(startup.appHolds)}
		writer, err := openMergeBotWriter(ctx, clock.Real(), boot, appCfg, mergeWindow, broker, slog.Default(), writeOptions...)
		if err != nil {
			slog.Error("dispatch: open the merge bot's writer", "error", err)
			startup.exitBoot()
		}
		labels, err := newMergeWindowLabels(ctx, broker, appCfg, boot.GitHubAPIBase, boot.MergeWindowCIGate, writeOptions...)
		if err != nil {
			slog.Error("dispatch: open the merge window's label writer", "error", err)
			startup.exitBoot()
		}
		bot := newMergeBot(boot, database.Pool, appCtx.GitHub(), appCtx.APIDeps(), worker, writer, judgeRules)
		evaluator := mergeWindowEvaluator(boot, database.Pool, appCtx.GitHub(), primaryApp, mergeWindow, bot, attributor, worker, judgeRules)
		view := mergebot.View{Bot: bot, Store: mergebotstore.New(database.Pool), Takes: new(mergebot.TakeCache)}
		if startup.natsClient != nil {
			view.Records = startCIRecordRevisions(ctx, startup.natsClient)
		}
		evaluator.Bot = view
		evaluator.Labels = labels
		evaluator.Events = appCtx.APIDeps().Events
		bot.WindowLease = func(ctx context.Context, pass func(context.Context) error) (bool, error) {
			return evaluator.LeasedPass(ctx, leases.jobs[jobMergeWindow], pass)
		}
		slog.Info("dispatch: merge window on", "repositories", mergeWindow, "queue_caps", boot.MergeWindowQueueCaps,
			"running_holder_limits", boot.MergeWindowRunningHolderLimits,
			"merge_bot_modes", boot.MergeBotModes, "merge_bot_group_sizes", boot.MergeBotGroupSizes,
			"ci_gate", boot.MergeWindowCIGate, "worker", redact.URL(boot.MergeWindowWorkerURL))
		if bot.BuildTester != nil && natsClient != nil {
			publisher := &lanerepair.Publisher{Bus: natsClient}
			bot.BuildTester.PublishTargetReports = publisher.PublishBuildTargetReports
		}
		startup.startMergeBot(ctx, bot, mergeWindow)
		runner.startJob(jobMergeWindow, func() {
			mergewindow.Run(ctx, evaluator, leases.jobs[jobMergeWindow], mergeWindowWakes...)
		})
	case len(boot.MergeWindowRepos) > 0:
		slog.Info("dispatch: merge window off: its reconcile and its evaluator need the GitHub App private key", "repositories", boot.MergeWindowRepos)
	}

	var cancelStopped <-chan struct{}
	switch {
	case mergeGroupCancel != nil && appCtx.GitHub() == nil:
		slog.Info("dispatch: merge group cancel off: the delivery intake that records its events needs the GitHub App private key", "entries", shownCancels)
	case mergeGroupCancel != nil:
		slog.Info("dispatch: merge group cancel on", "entries", shownCancels, "app_id", boot.CancelApp.ID,
			"commit", buildCommit, "build", buildversion.String())
		cancelStopped = runner.startTrackedJob(jobMergeGroupCancel, func() {
			(&mergecancel.Worker{DB: database.Pool, GitHub: mergeGroupCancel, Entries: boot.MergeGroupCancels, Wake: mergeGroupCancelWake}).Run(ctx)
		})
	}
	startup.waitCancel = func() { waitForJob(cancelStopped) }
	startup.waitMergeReads = func() { waitForJob(mergeReadsStopped) }

	appCtx.Architecture().GitHubReads = recordGitHubRead
	appCtx.Architecture().PushIntakeHold = delivery.PushIntakeHold()
	runner.startJob(jobArchitectureImport, func() {
		boot.beforeArchitectureImport(ctx, appCtx.Architecture(), leases.jobs[jobArchitectureImport], boot.LeaseInterval)
		architecture.Run(ctx, appCtx.Architecture(), leases.jobs[jobArchitectureImport], boot.LeaseInterval)
	})

	if runner.allows(jobGitHubRateReading) {
		if gitHub := appCtx.GitHub(); gitHub != nil {
			slog.Info("dispatch: reading the GitHub rate counters of each installation of the App", "client_id", appCfg.ClientID, "interval", githubrate.Interval)
			runner.startJob(jobGitHubRateReading, func() {
				runRateReading(ctx, gitHub, slog.Default(),
					cmp.Or(boot.RateReadingBeforeReset, githubrate.BeforeReset), rateScopes)
			})
		} else {
			slog.Info("dispatch: GitHub rate reading off: it needs the GitHub App private key")
		}
	}
	var gitHubRateStopped <-chan struct{}
	rates, stopRates := context.WithCancel(context.WithoutCancel(ctx))
	if natsClient != nil {
		identity := githubrateevents.NewIdentity(githubrateevents.ProgramDispatch, "", processStarted)
		period := cmp.Or(boot.GitHubRatePublishPeriod, githubrateevents.Interval)
		slog.Info("dispatch: publishing the process's GitHub API use every minute", "process", identity.Process, "deployment", identity.Deployment)
		gitHubRateStopped = runner.startTrackedJob(jobGitHubRatePublisher, func() {
			pass := githubrateevents.NewPass(githubRateConfig(busGitHubRate(natsClient), busGitHubRateReady(natsClient), gitHubCalls, rateScopes, identity,
				startup.githubRatePublications, func() time.Time { return startup.exitDeadline }, slog.Default()))
			startup.holds.beforeRateRun(rates, pass)
			pass.RunEvery(rates, period)
		})
	} else {
		gitHubCalls.SetAccumulator(nil, false)
	}
	startup.stopGitHubRate = func() {
		stopRates()
		waitForJob(gitHubRateStopped)
	}
	startup.recordGitHubRead = recordGitHubRead
	startup.gitHubReadCopy = gitHubReadCopy
	return func() {
		stopRedelivery()
		stopCIPolling()
	}
}

// redeliveryServiceWait bounds how long a start waits for the webhook redelivery service's
// subscription. The subscription waits for NATS, so a NATS that falls silent as Dispatch starts
// would keep Dispatch from serving; after this wait Dispatch serves, and the subscription comes up
// when NATS answers again.
const redeliveryServiceWait = 5 * time.Second

// serveRedelivery starts the webhook redelivery service and waits for its subscription for at most
// redeliveryServiceWait. The stop it returns ends the service, also one whose subscription is still
// waiting for NATS.
func serveRedelivery(ctx context.Context, client *bus.Client, handle func(context.Context, bus.DispatchRedeliveryRequest) (bus.DispatchRedeliveryAnswer, error)) (func(), error) {
	service, cancel := context.WithCancel(context.WithoutCancel(ctx))
	var mu sync.Mutex
	stopped := false
	var end func()
	result := make(chan error, 1)
	go func() {
		served, err := bus.ServeDispatchRedelivery(service, client, handle)
		if err == nil {
			mu.Lock()
			if stopped {
				mu.Unlock()
				served()
			} else {
				end = served
				mu.Unlock()
			}
		}
		result <- err
	}()
	stop := sync.OnceFunc(func() {
		mu.Lock()
		stopped = true
		served := end
		mu.Unlock()
		cancel()
		if served != nil {
			served()
		}
	})
	wait := time.NewTimer(redeliveryServiceWait)
	defer wait.Stop()
	select {
	case err := <-result:
		if err != nil {
			stop()
			return nil, err
		}
	case <-wait.C:
		slog.Warn("dispatch: the webhook redelivery hold and attempt service waits for NATS, and Dispatch serves meanwhile", "waited", redeliveryServiceWait)
		go func() {
			if err := <-result; err != nil && service.Err() == nil {
				slog.Error("dispatch: start webhook redelivery hold and attempt service", "error", err)
			}
		}()
	}
	return stop, nil
}

func (boot *bootConfig) mergeGroupCancelClient(limits githubapp.Limits, counted *githubrate.Counter, conditional *githubapp.ConditionalReads) (*githubapp.CancelClient, error) {
	if len(boot.MergeGroupCancels) == 0 {
		return nil, nil
	}
	return githubapp.NewCancelClient(boot.CancelApp, boot.GitHubAPIBase, githubapp.WithLimits(limits), githubapp.WithRateCounter(counted), githubapp.WithConditionalReads(conditional))
}

func mergeBotRepositories(modes mergebot.Modes, window []string) []string {
	return slices.DeleteFunc(slices.Clone(window), func(repo string) bool { return modes.Of(repo) == mergebot.ModeOff })
}

func (startup *startupState) startMergeBot(ctx context.Context, bot *mergebot.Bot, repos []string) {
	stopped := startMergeBotLoop(ctx, &startup.runner, bot, repos)
	startup.waitMergeBot = func() { waitForJob(stopped) }
}
