package main

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"os"
	"slices"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/githubrateevents"
	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/internal/dispatch/architecture"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	mergecancel "github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
	"github.com/sjawhar/envoy/internal/redact"
)

func (startup *startupState) startGitHubLoops() func() {
	stopCIPolling := func() {}
	ctx, database, appCfg := startup.ctx, startup.database, startup.appCfg
	boot, natsClient, gitHubCalls := startup.boot, startup.natsClient, startup.gitHubCalls
	appCtx, mergeWindow, attributor, broker := startup.appCtx, startup.mergeWindow, startup.attributor, startup.broker
	approvalCheck := startup.approvalCheck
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

	var sweeper *redeliver.Sweeper
	var err error
	if runner.allows(jobWebhookRedelivery) {
		sweeper, err = webhookSweeper(natsClient, database, appCfg, boot.GitHubAPIBase, boot.NATSReplicas, boot.RedeliveryHook, serverSweepAppID, gitHubCalls, startup.gitHubConditional)
		if err != nil {
			slog.Error("dispatch: open webhook redelivery", "error", err)
			startup.exitBoot()
		}
		redeliveryInterval := redeliver.Interval
		if boot.RedeliveryInterval > 0 {
			redeliveryInterval = boot.RedeliveryInterval
		}
		if sweeper != nil {
			sweeper.GitHubReads = recordGitHubRead
			slog.Info("dispatch: redelivering the GitHub App webhook's failed deliveries", "client_id", appCfg.ClientID, "interval", redeliveryInterval, "hook", sweeper.Hook)
			runner.startJob(jobWebhookRedelivery, func() { sweeper.Run(ctx, redeliveryInterval, leases.jobs[jobWebhookRedelivery]) })
		} else {
			slog.Info("dispatch: webhook redelivery off: it needs NATS and the GitHub App private key")
		}
	}

	if startup.ciPollingAvailable && recordCIPollingJobs(runner) {
		pollCtx, cancel := context.WithCancel(ctx)
		stopped := make(chan struct{})
		var endWatch func(time.Time)
		go func() {
			defer close(stopped)
			endWatch = startup.runLegacyCIPolling(pollCtx, recordGitHubRead)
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
		mergeReads, err := mergeStateLoop(natsClient, database, appCfg, boot.GitHubAPIBase, gitHubCalls, startup.gitHubConditional)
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
	if err := mergeBotNeedsAppKey(boot, appCfg); err != nil {
		slog.Error("dispatch: start the merge bot", "error", err)
		startup.exitBoot()
	}
	readGitHub := startup.deliveryGitHubReader()
	if readGitHub != nil && runner.allows(jobMergeWindowReconcile) {
		botRepos := mergeBotRepositories(boot.MergeBotModes, mergeWindow)
		window := delivery.NewWindowReconcile(database.Pool, readGitHub, cievents.StoreReader{Queryer: database.Pool}, mergeWindow, slog.Default()).
			WithLegacyCI(startup.windowReconcileRecords).WithVerdictApp(boot.VerdictAppID).
			WithHeads(attributor, broker).WithApprovalCheck(approvalCheck).WithMergeableReadSince(startup.mergeableReadSince, processes.LiveWindow).
			WithEveryPullRequest(botRepos).WithGitHubReadiness(mergeWindow).WithRepositoryBranchRefresh(boot.ResultsGitHubRepository)
		if natsClient != nil && len(mergeWindow) > 0 {
			window = window.WithEventFeed(delivery.NewWindowEventFeed(natsClient))
		}
		if worker, tokens := appCtx.ConflictWorker(), approvalCarryTokens(appCtx.GitHub(), boot.MergeWindowContentsTokens); worker != nil && tokens != nil {
			window = window.WithApprovalCarry(worker, tokens)
		} else {
			slog.Info("dispatch: readiness approval carry off: it needs the conflict worker and a contents token source",
				"worker", worker != nil, "contents_tokens", tokens != nil)
		}
		runner.startJob(jobMergeWindowReconcile, func() {
			windowLeases := leases.jobs[jobMergeWindowReconcile]
			window.Run(ctx, windowLeases, windowLeases, windowLeases, windowRefreshWake, boot.LeaseInterval)
		})
	}
	switch {
	case !runner.allows(jobMergeWindowReconcile):
	case readGitHub != nil && appCtx.GitHub() == nil && len(mergeWindow) > 0:
		evaluator := mergeWindowEvaluator(boot, database.Pool, readGitHub, mergeWindow, nil, attributor, appCtx.ConflictWorker())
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
			githubapp.WithConditionalReads(startup.gitHubConditional)}
		writer, err := openMergeBotWriter(ctx, boot, appCfg, mergeWindow, broker, slog.Default(), writeOptions...)
		if err != nil {
			slog.Error("dispatch: open the merge bot's writer", "error", err)
			startup.exitBoot()
		}
		labels, err := newMergeWindowLabels(ctx, broker, appCfg, boot.GitHubAPIBase, boot.MergeWindowCIGate, writeOptions...)
		if err != nil {
			slog.Error("dispatch: open the merge window's label writer", "error", err)
			startup.exitBoot()
		}
		bot := newMergeBot(boot, database.Pool, appCtx.GitHub(), appCtx.APIDeps(), worker, writer)
		evaluator := mergeWindowEvaluator(boot, database.Pool, appCtx.GitHub(), mergeWindow, bot, attributor, worker)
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
			"merge_bot_modes", boot.MergeBotModes, "merge_bot_group_sizes", boot.MergeBotGroupSizes, "approval_check", approvalCheck.Name, "approval_app_id", approvalCheck.AppID,
			"ci_gate", boot.MergeWindowCIGate, "worker", redact.URL(boot.MergeWindowWorkerURL))
		startMergeBotLoop(bot, mergeWindow, func() { runner.startJob(jobMergeBot, func() { bot.Run(ctx) }) })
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
	appCtx.Architecture().ScheduledLog = slog.New(slog.NewJSONHandler(startup.log, nil))
	appCtx.Architecture().PushIntakeHold = delivery.PushIntakeHold()
	runner.startJob(jobArchitectureImport, func() {
		architecture.Run(ctx, appCtx.Architecture(), leases.jobs[jobArchitectureImport], boot.ArchitectureImportAtStart || boot.LeaseInterval > 0, cmp.Or(boot.LeaseInterval, architecture.SyncInterval))
	})

	if runner.allows(jobGitHubRateReading) {
		if gitHub := appCtx.GitHub(); gitHub != nil {
			slog.Info("dispatch: reading the GitHub rate counters of each installation of the App", "client_id", appCfg.ClientID, "interval", githubrate.Interval)
			runner.startJob(jobGitHubRateReading, func() {
				runRateReading(ctx, gitHub, slog.New(slog.NewJSONHandler(os.Stderr, nil)),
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
			githubRatePass(busGitHubRate(natsClient), busGitHubRateReady(natsClient), gitHubCalls, rateScopes, identity,
				startup.githubRatePublications, nil, func() time.Time { return startup.exitDeadline }, slog.Default()).RunEvery(rates, period)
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
	startup.sweeper = sweeper
	return stopCIPolling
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

// approvalCarryTokens is the contents token source the readiness approval carry gives the conflict
// worker: the App's own where Dispatch holds the App key, else the broker's, which the read-only
// merge window also uses. Nil where Dispatch has neither.
func approvalCarryTokens(app *githubapp.Client, broker githubapp.RepositoryTokenSource) delivery.ContentsTokenSource {
	switch {
	case app != nil:
		return app.RepositoryContentsToken
	case broker != nil:
		return func(ctx context.Context, owner, repo string) (string, time.Time, error) {
			token, installation, expires, err := broker(ctx, owner, repo)
			if err != nil {
				return "", time.Time{}, err
			}
			if token == "" || installation <= 0 || !expires.After(time.Now()) {
				return "", time.Time{}, errors.New("the broker Contents token source returned no live installation token")
			}
			return token, expires, nil
		}
	}
	return nil
}
