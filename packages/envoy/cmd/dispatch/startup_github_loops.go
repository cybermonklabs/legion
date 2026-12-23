package main

import (
	"cmp"
	"context"
	"log/slog"
	"os"
	"slices"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/githubrateevents"
	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/architecture"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	mergecancel "github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/redact"
)

func (startup *startupState) startGitHubLoops() {
	ctx, database, appCfg := startup.ctx, startup.database, startup.appCfg
	boot, natsClient, gitHubCalls := startup.boot, startup.natsClient, startup.gitHubCalls
	reconciler, ciReconcileInterval := startup.reconciler, startup.ciReconcileInterval
	appCtx, mergeWindow, attributor, broker := startup.appCtx, startup.mergeWindow, startup.attributor, startup.broker
	approvalCheck := startup.approvalCheck
	leases, wakes := startup.leases, startup.wakes
	gitHubReadsWake, windowRefreshWake := wakes.gitHubReads, wakes.windowRefresh
	mergeWindowWakes, mergeGroupCancelWake := wakes.mergeWindow, wakes.mergeGroupCancel
	redeliverLeases, ciReconcileLeases, ciVerifyLeases := leases.redeliver, leases.ciReconcile, leases.ciVerify
	windowReconcileLeases, mergeWindowLeases := leases.windowReconcile, leases.mergeWindow
	architectureImportLeases := leases.architectureImport
	mergeGroupCancel, err := boot.mergeGroupCancelClient(ratelimit.New(database.Pool), gitHubCalls)
	if err != nil {
		slog.Error("dispatch: build the merge-group cancel App client", "error", err)
		startup.exitBoot()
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
	if appCfg != nil {
		attempts := store.NewGitHubReadAttempts(database.Pool)
		recordGitHubRead = attempts.Record
		gitHubReadCopy = &githubreads.Copy{}
		go gitHubReadCopy.Run(ctx, attempts.All, gitHubReadsWake, slog.Default())
	}

	sweeper, err := webhookSweeper(natsClient, database, appCfg, boot.GitHubAPIBase, boot.NATSReplicas, boot.RedeliveryHook, 0, gitHubCalls)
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
		go sweeper.Run(ctx, redeliveryInterval, redeliverLeases)
	} else {
		slog.Info("dispatch: webhook redelivery off: it needs NATS and the GitHub App private key")
	}

	if reconciler != nil {
		slog.Info("dispatch: reconciling the CI records GitHub's webhook never delivered", "client_id", appCfg.ClientID, "interval", ciReconcileInterval)
		if boot.VerdictAppID == "" {
			slog.Info("dispatch: CI reconcile trusts no tester or architect runs and leaves out no verdict App's check suites: both verdict App settings are unset; set DISPATCH_VERDICT_APP_ID to the listener's ENVOY_VERDICT_APP_ID. It still records only the suites of GitHub Actions or of no App")
		}
		reconciler.GitHubReads = recordGitHubRead
		reconciler.PassDeadline = boot.CIReconcilePassDeadline
		ciReconcileFirstTick := duty.TickAfterInterval
		if boot.CIReconcileAtStart {
			ciReconcileFirstTick = duty.TickAtStart
		}
		go duty.RunLeased(ctx, ciReconcileLeases, cireconcile.Lease, ciReconcileInterval, ciReconcileFirstTick, reconciler.Pass)
		reconciler.VerifyLeases = ciVerifyLeases
		go duty.RunWoken(ctx, duty.WokenLoop{
			MinGap: cireconcile.VerifyInterval,
			Pass:   reconciler.Verify,
		})
	} else {
		slog.Info("dispatch: CI reconcile off: it needs NATS and the GitHub App private key")
	}
	mergeReads, err := mergeStateLoop(natsClient, database, appCfg, boot.GitHubAPIBase, gitHubCalls)
	if err != nil {
		slog.Error("dispatch: open the merge-state reader", "error", err)
		startup.exitBoot()
	}
	if mergeReads != nil {
		slog.Info("dispatch: reading the merge state of pull requests with a subscribed session", "client_id", appCfg.ClientID, "interval", mergeReads.MinGap)
		go duty.RunWoken(ctx, *mergeReads)
	} else {
		slog.Info("dispatch: merge-state reads off: they need NATS and the GitHub App private key")
	}
	if err := mergeBotNeedsAppKey(boot, appCfg); err != nil {
		slog.Error("dispatch: start the merge bot", "error", err)
		startup.exitBoot()
	}
	var census *censusInventories
	var readDirectInventory func(context.Context, string) (delivery.OpenPullInventory, error)
	switch {
	case len(mergeWindow) > 0:
		every, inventories := planWindowInventories(boot, mergeWindow)
		census = inventories
		window := delivery.NewWindowReconcile(database.Pool, appCtx.GitHub(), startup.windowReconcileRecords, mergeWindow, slog.Default()).
			WithHeads(attributor, broker).WithApprovalCheck(approvalCheck).WithMergeableReadSince(startup.mergeableReadSince, processes.LiveWindow).
			WithEveryPullRequest(every)
		if census != nil {
			readDirectInventory = window.CensusOpenInventory
			if len(every) > 0 {
				window.WithOpenPullInventory(census.done, census.observe)
			}
		}
		go window.Run(ctx, windowReconcileLeases, windowRefreshWake)
		worker := appCtx.ConflictWorker()
		writer, err := openMergeBotWriter(ctx, boot, appCfg, mergeWindow, slog.Default(),
			githubapp.WithLimits(ratelimit.New(database.Pool)), githubapp.WithRateCounter(gitHubCalls))
		if err != nil {
			slog.Error("dispatch: open the merge bot's writer", "error", err)
			startup.exitBoot()
		}
		bot := newMergeBot(boot, database.Pool, appCtx.GitHub(), appCtx.APIDeps(), worker, writer)
		evaluator := mergeWindowEvaluator(boot, database.Pool, appCtx.GitHub(), mergeWindow, bot, attributor, worker)
		evaluator.Bot = mergebot.View{Bot: bot, Store: mergebotstore.New(database.Pool), Takes: new(mergebot.TakeCache)}
		evaluator.Events = appCtx.APIDeps().Events
		bot.WindowLease = func(ctx context.Context, pass func(context.Context) error) (bool, error) {
			return evaluator.LeasedPass(ctx, mergeWindowLeases, pass)
		}
		slog.Info("dispatch: merge window on", "repositories", mergeWindow, "queue_caps", boot.MergeWindowQueueCaps,
			"merge_bot_modes", boot.MergeBotModes, "merge_bot_group_sizes", boot.MergeBotGroupSizes, "approval_check", approvalCheck.Name, "approval_app_id", approvalCheck.AppID,
			"worker", redact.URL(boot.MergeWindowWorkerURL))
		startMergeBotLoop(bot, mergeWindow, func() { go bot.Run(ctx) })
		go mergewindow.Run(ctx, evaluator, mergeWindowLeases, mergeWindowWakes...)
	case len(boot.MergeWindowRepos) > 0:
		slog.Info("dispatch: merge window off: its reconcile and its evaluator need the GitHub App private key", "repositories", boot.MergeWindowRepos)
	}
	if boot.DaemonProofCensus != "" {
		reader := api.NewGateReader(appCtx.APIDeps(), appCtx.ConflictWorker())
		go runDaemonProofCensus(ctx, boot.DaemonProofCensus, cmp.Or(buildCommit, buildversion.String()), boot.MergeWindowRepos,
			slog.New(slog.NewJSONHandler(os.Stderr, nil)),
			func(ctx context.Context) api.DaemonProofCensusReport {
				return reader.DaemonProofCensus(ctx, boot.MergeWindowRepos, census.await(ctx, readDirectInventory))
			})
	}

	cancelStopped := make(chan struct{})
	switch {
	case mergeGroupCancel != nil && appCtx.GitHub() == nil:
		slog.Info("dispatch: merge group cancel off: the delivery intake that records its events needs the GitHub App private key", "entries", shownCancels)
		close(cancelStopped)
	case mergeGroupCancel != nil:
		slog.Info("dispatch: merge group cancel on", "entries", shownCancels, "app_id", boot.CancelApp.ID,
			"commit", buildCommit, "build", buildversion.String())
		go func() {
			defer close(cancelStopped)
			(&mergecancel.Worker{DB: database.Pool, GitHub: mergeGroupCancel, Entries: boot.MergeGroupCancels, Wake: mergeGroupCancelWake}).Run(ctx)
		}()
	default:
		close(cancelStopped)
	}
	startup.waitCancel = func() { <-cancelStopped }

	appCtx.Architecture().GitHubReads = recordGitHubRead
	appCtx.Architecture().ScheduledLog = slog.New(slog.NewJSONHandler(os.Stderr, nil))
	appCtx.Architecture().PushIntakeHold = delivery.PushIntakeHold()
	go architecture.Run(ctx, appCtx.Architecture(), architectureImportLeases, boot.ArchitectureImportAtStart)

	if gitHub := appCtx.GitHub(); gitHub != nil {
		slog.Info("dispatch: reading the GitHub rate counters of each installation of the App", "client_id", appCfg.ClientID, "interval", githubrate.Interval)
		go runRateReading(ctx, gitHub, slog.New(slog.NewJSONHandler(os.Stderr, nil)),
			cmp.Or(boot.RateReadingBeforeReset, githubrate.BeforeReset), rateScopes)
	} else {
		slog.Info("dispatch: GitHub rate reading off: it needs the GitHub App private key")
	}
	gitHubRateStopped := make(chan struct{})
	rates, stopRates := context.WithCancel(context.WithoutCancel(ctx))
	if natsClient != nil {
		identity := githubrateevents.NewIdentity(githubrateevents.ProgramDispatch, "", processStarted)
		slog.Info("dispatch: publishing the process's GitHub API use every minute", "process", identity.Process, "deployment", identity.Deployment)
		go func() {
			defer close(gitHubRateStopped)
			githubRatePass(busGitHubRate(natsClient), busGitHubRateReady(natsClient), gitHubCalls, rateScopes, identity,
				startup.githubRatePublications, nil, func() time.Time { return startup.exitDeadline }, slog.Default()).Run(rates)
		}()
	} else {
		gitHubCalls.SetAccumulator(nil, false)
		close(gitHubRateStopped)
	}
	startup.stopGitHubRate = func() {
		stopRates()
		<-gitHubRateStopped
	}
	startup.recordGitHubRead = recordGitHubRead
	startup.gitHubReadCopy = gitHubReadCopy
	startup.sweeper = sweeper
}

func (boot *bootConfig) mergeGroupCancelClient(limits githubapp.Limits, counted *githubrate.Counter) (*githubapp.CancelClient, error) {
	if len(boot.MergeGroupCancels) == 0 {
		return nil, nil
	}
	return githubapp.NewCancelClient(boot.CancelApp, boot.GitHubAPIBase, githubapp.WithLimits(limits), githubapp.WithRateCounter(counted))
}

func mergeBotRepositories(modes mergebot.Modes, window []string) []string {
	return slices.DeleteFunc(slices.Clone(window), func(repo string) bool { return modes.Of(repo) == mergebot.ModeOff })
}
