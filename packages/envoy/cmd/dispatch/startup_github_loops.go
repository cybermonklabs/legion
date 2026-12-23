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
	leases, wakes, runner := startup.leases, startup.wakes, &startup.runner
	gitHubReadsWake, windowRefreshWake := wakes.gitHubReads, wakes.windowRefresh
	mergeWindowWakes, mergeGroupCancelWake := wakes.mergeWindow, wakes.mergeGroupCancel
	// The merge-group cancel's own App client (DISPATCH_MERGE_GROUP_CANCELS, DISPATCH_CANCEL_APP_*),
	// built only when the list names an entry, on the GitHub rate limits every process shares and
	// the process's one count of its calls to GitHub. No reader of the API's client is handed it:
	// the cancel worker is its one reader. The worker is a woken loop with no lease, whose durable
	// claim on each event is the one exclusion between processes (mergecancel.Worker), so it
	// reserves nothing of the lease pool. It runs only beside the App's key: without it the
	// delivery intakes, which record the events it works, are idle (delivery.StartIntakes). A
	// process whose roles do not run the worker builds no client.
	var mergeGroupCancel *githubapp.CancelClient
	if runner.allows(jobMergeGroupCancel) {
		client, err := boot.mergeGroupCancelClient(ratelimit.New(database.Pool), gitHubCalls)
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
	// The process's github_rate set (githubRateScopes): the App and the merge-group cancel's App
	// where it runs, the none scope, the installations the rate reading lists (below), and each
	// installation a client registers a token of, which the counter tells of
	// (githubrate.Counter.OnInstallation): the cancel App's installations among them, which no list
	// names. It is built before the cancel worker starts, so its first token is seen.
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
	// Each of the four loops that read GitHub under a lease - the webhook redelivery sweep, the CI
	// reconcile and the architecture import below, and the delivery reconcile startDelivery starts
	// - records its newest attempt in the record of GitHub reads (githubreads,
	// store.GitHubReadAttempts) when its pass ends, and this process keeps a copy of the record,
	// loaded at start and again at every write any process makes (the wake configureWakes
	// registers), which GET /healthz answers from (gitHubReads), so the probe sends the database
	// nothing. Without the GitHub App no loop reads GitHub, and there is nothing to record or keep.
	var (
		recordGitHubRead githubreads.Recorder
		gitHubReadCopy   *githubreads.Copy
	)
	if appCfg != nil && runner.allows(jobGitHubReadsCopy) {
		attempts := store.NewGitHubReadAttempts(database.Pool)
		recordGitHubRead = attempts.Record
		gitHubReadCopy = &githubreads.Copy{}
		// Woken loop keeping this process's copy of GitHub read attempts.
		runner.startJob(jobGitHubReadsCopy, func() { gitHubReadCopy.Run(ctx, attempts.All, gitHubReadsWake, slog.Default()) })
	}

	var sweeper *redeliver.Sweeper
	var err error
	if runner.allows(jobWebhookRedelivery) {
		sweeper, err = webhookSweeper(natsClient, database, appCfg, boot.GitHubAPIBase, boot.NATSReplicas, boot.RedeliveryHook, 0, gitHubCalls)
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
			// Timer that stays.
			runner.startJob(jobWebhookRedelivery, func() { sweeper.Run(ctx, redeliveryInterval, leases.jobs[jobWebhookRedelivery]) })
		} else {
			slog.Info("dispatch: webhook redelivery off: it needs NATS and the GitHub App private key")
		}
	}

	// cireconcile.Reconciler.Pass repairs the heads' CI records, then reads CI-results runs
	// an event missed (cireconcile.readCIResultsRuns).
	// buildAppContext builds the pass, before the app context, since whether it runs decides how
	// the check states settler treats the record of a current head.
	if reconciler != nil {
		slog.Info("dispatch: reconciling the CI records GitHub's webhook never delivered", "client_id", appCfg.ClientID, "interval", ciReconcileInterval)
		if boot.VerdictAppID == "" {
			slog.Info("dispatch: CI reconcile trusts no tester or architect runs and leaves out no verdict App's check suites: both verdict App settings are unset; set DISPATCH_VERDICT_APP_ID to the listener's ENVOY_VERDICT_APP_ID. It still records only the suites of GitHub Actions or of no App")
		}
		reconciler.GitHubReads = recordGitHubRead
		reconciler.PassDeadline = boot.CIReconcilePassDeadline
		// ciReconcileFirstTick selects when the loop first tries to run a leased pass.
		ciReconcileFirstTick := duty.TickAfterInterval
		if boot.CIReconcileAtStart {
			ciReconcileFirstTick = duty.TickAtStart
		}
		// The period argument is what makes one process serve each period (duty_passes): the
		// lease alone only keeps two passes from overlapping, and the App's budget pays for every
		// pass that runs.
		// Timer that stays.
		runner.startJob(jobCIReconcile, func() {
			duty.RunLeased(ctx, leases.jobs[jobCIReconcile], cireconcile.Lease, ciReconcileInterval, ciReconcileFirstTick, reconciler.Pass)
		})
		// A listener with ENVOY_CI_VERIFY on publishes a head's settlement only after this loop has
		// read the head from GitHub after it asked, and every listener asks it to read a head it
		// holds on a run whose end may be lost (cistore's read requests). With boot.LeaseInterval
		// zero, it lists verify requests every cireconcile.VerifyInterval and read requests at
		// most once each cireconcile.ReadRequestInterval, with no lease. A nonzero value, which
		// only a test sets (DISPATCH_TEST_LEASE_INTERVAL), replaces those intervals, each
		// verify retry wait and this loop's MinGap. It answers any requests under a lease of its
		// own (VerifyLeases), so a pass with nothing to answer takes no lease connection and logs
		// nothing, and a reconcile pass that runs for minutes holds none back.
		reconciler.VerifyLeases = leases.jobs[jobCIVerify]
		reconciler.VerifyEvery = boot.LeaseInterval
		// Woken loop: RunWoken schedules the verify poll without a notification wake.
		runner.startJob(jobCIVerify, func() {
			duty.RunWoken(ctx, duty.WokenLoop{MinGap: cmp.Or(boot.LeaseInterval, cireconcile.VerifyInterval), Pass: reconciler.Verify})
		})
	} else if runner.allows(jobCIReconcile) {
		slog.Info("dispatch: CI reconcile off: it needs NATS and the GitHub App private key")
	}
	// GitHub sends no event when a push to the base makes a pull request's head conflict, so the
	// webhook listener records which pull requests with a subscribed session owe a read of their
	// merge state (internal/mergestate), and this loop reads them, five to a GraphQL query, and
	// confirms each conflict with a second read a minute later for the listener to publish.
	if runner.allows(jobMergeStateReads) {
		mergeReads, err := mergeStateLoop(natsClient, database, appCfg, boot.GitHubAPIBase, gitHubCalls)
		if err != nil {
			slog.Error("dispatch: open the merge-state reader", "error", err)
			startup.exitBoot()
		}
		if mergeReads != nil {
			slog.Info("dispatch: reading the merge state of pull requests with a subscribed session", "client_id", appCfg.ClientID, "interval", mergeReads.MinGap)
			// Woken loop: RunWoken schedules a pass every mergestate.PassInterval.
			runner.startJob(jobMergeStateReads, func() { duty.RunWoken(ctx, *mergeReads) })
		} else {
			slog.Info("dispatch: merge-state reads off: they need NATS and the GitHub App private key")
		}
	}
	// mergeWindow holds no repository without the App's key, so a mode that writes is checked
	// against the configured list, before the switch below would only log the window off.
	if err := mergeBotNeedsAppKey(boot, appCfg); err != nil {
		slog.Error("dispatch: start the merge bot", "error", err)
		startup.exitBoot()
	}
	switch {
	case !runner.allows(jobMergeWindowReconcile):
	case len(mergeWindow) > 0:
		window := delivery.NewWindowReconcile(database.Pool, appCtx.GitHub(), startup.windowReconcileRecords, mergeWindow, slog.Default()).
			WithHeads(attributor, broker).WithApprovalCheck(approvalCheck).WithMergeableReadSince(startup.mergeableReadSince, processes.LiveWindow).
			WithEveryPullRequest(mergeBotRepositories(boot.MergeBotModes, mergeWindow))
		// The reconcile's runner alone takes the refresh wake (delivery.MergeWindowRefreshChannel),
		// which asks for reads of GitHub; the evaluator below is woken by the facts those reads write
		// (mergewindow.MergeWindowChannel) and by Dispatch's events, never by a request for a read.
		// Woken loop with recurring reconciliation passes.
		runner.startJob(jobMergeWindowReconcile, func() {
			window.Run(ctx, leases.jobs[jobMergeWindowReconcile], windowRefreshWake, boot.LeaseInterval)
		})
		// The window's evaluator posts the merge-window check run to each head whose verdict
		// changed, through the App, asking the conflict worker for the answers it lacks. The merge
		// bot is its hook: each pass that judges a repository hands it the evaluation, which it only
		// keeps, and its own loop records the group that evaluation builds and the outcome of each
		// head that left the merge queue, reading GitHub outside the window's passes. A repository
		// DISPATCH_MERGE_BOT_MODES leaves off gets nothing recorded. The bot's view (mergebot.View)
		// is what the window reads of a repository whose bot is on: the members of its groups in
		// flight, its exclusions, its issues' revisions, and whether it would take each pull request
		// that could hold others. A group's start or end and each change of a fact of R1 write a row
		// of the decision journal (merge_window_events), whose insert wakes the evaluator on
		// mergewindow.MergeWindowChannel.
		worker := appCtx.ConflictWorker()
		// The bot's writes take the secrets broker's profiles, on the process's shared rate limits
		// and count of calls to GitHub; a mode that writes refuses the start while a profile it
		// needs is not served (openMergeBotWriter).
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
			return evaluator.LeasedPass(ctx, leases.jobs[jobMergeWindow], pass)
		}
		slog.Info("dispatch: merge window on", "repositories", mergeWindow, "queue_caps", boot.MergeWindowQueueCaps,
			"merge_bot_modes", boot.MergeBotModes, "merge_bot_group_sizes", boot.MergeBotGroupSizes, "approval_check", approvalCheck.Name, "approval_app_id", approvalCheck.AppID,
			"worker", redact.URL(boot.MergeWindowWorkerURL))
		// Timer that stays, also woken by a new evaluation.
		startMergeBotLoop(bot, mergeWindow, func() { runner.startJob(jobMergeBot, func() { bot.Run(ctx) }) })
		// Woken loop with due-time and recurring evaluation passes.
		runner.startJob(jobMergeWindow, func() {
			mergewindow.Run(ctx, evaluator, leases.jobs[jobMergeWindow], mergeWindowWakes...)
		})
	case len(boot.MergeWindowRepos) > 0:
		slog.Info("dispatch: merge window off: its reconcile and its evaluator need the GitHub App private key", "repositories", boot.MergeWindowRepos)
	}

	// cancelStopped is closed once the merge-group cancel's worker has stopped: its Run returns
	// once ctx is cancelled and its last pass has returned, after it has released through the pool
	// the events it left waiting (mergecancel.ReleaseWaiting). It is nil where no worker runs, so
	// nothing waits for it. Every way out that waits for the keyword fill waits for it too
	// (waitCancel), before the pool closes.
	var cancelStopped <-chan struct{}
	switch {
	case mergeGroupCancel != nil && appCtx.GitHub() == nil:
		slog.Info("dispatch: merge group cancel off: the delivery intake that records its events needs the GitHub App private key", "entries", shownCancels)
	case mergeGroupCancel != nil:
		slog.Info("dispatch: merge group cancel on", "entries", shownCancels, "app_id", boot.CancelApp.ID,
			"commit", buildCommit, "build", buildversion.String())
		// Woken loop; each event's durable claim excludes another process.
		cancelStopped = runner.startTrackedJob(jobMergeGroupCancel, func() {
			(&mergecancel.Worker{DB: database.Pool, GitHub: mergeGroupCancel, Entries: boot.MergeGroupCancels, Wake: mergeGroupCancelWake}).Run(ctx)
		})
	}
	// waitCancel waits for the merge-group cancel's worker to stop; only a cancelled ctx stops it.
	startup.waitCancel = func() { waitForJob(cancelStopped) }

	appCtx.Architecture().GitHubReads = recordGitHubRead
	appCtx.Architecture().ScheduledLog = slog.New(slog.NewJSONHandler(os.Stderr, nil))
	// Set with NATS or without: the hold's row in the database, whichever process holds it, decides
	// whether a scheduled pass may skip a synced source.
	appCtx.Architecture().PushIntakeHold = delivery.PushIntakeHold()
	// Timer that stays.
	runner.startJob(jobArchitectureImport, func() {
		architecture.Run(ctx, appCtx.Architecture(), leases.jobs[jobArchitectureImport], boot.ArchitectureImportAtStart || boot.LeaseInterval > 0, cmp.Or(boot.LeaseInterval, architecture.SyncInterval))
	})

	// The GitHub rate reading: every 10 minutes, and once in the last minute before each counter
	// resets, one github_rate_reading line for each installation of the App, through a JSON logger
	// of its own, so a log store reads the line's fields where the rest of the log is text. It reads
	// with the API's client, which counts on gitHubCalls with the CI reconcile's, and needs the
	// App's private key. Each list of the App's installations it reads is also the installations of
	// the process's github_rate set (githubRateScopes).
	if runner.allows(jobGitHubRateReading) {
		if gitHub := appCtx.GitHub(); gitHub != nil {
			slog.Info("dispatch: reading the GitHub rate counters of each installation of the App", "client_id", appCfg.ClientID, "interval", githubrate.Interval)
			// Timer that stays.
			runner.startJob(jobGitHubRateReading, func() {
				runRateReading(ctx, gitHub, slog.New(slog.NewJSONHandler(os.Stderr, nil)),
					cmp.Or(boot.RateReadingBeforeReset, githubrate.BeforeReset), rateScopes)
			})
		} else {
			slog.Info("dispatch: GitHub rate reading off: it needs the GitHub App private key")
		}
	}
	// The process's GitHub API use: every minute, one github_rate message for each scope of its
	// set, quiet minutes included, on the notification stream (githubRatePass). It needs NATS and
	// calls no GitHub. It runs past the process context, so the calls the HTTP drain and the
	// intakes' stop make after the signal are in its final messages: main stops it once serving has
	// stopped (stopGitHubRate), and its stop ends by the serving exit deadline (exitDeadline, zero
	// on a boot return, which leaves githubrateevents.ShutdownGrace as the bound).
	var gitHubRateStopped <-chan struct{}
	rates, stopRates := context.WithCancel(context.WithoutCancel(ctx))
	if natsClient != nil {
		identity := githubrateevents.NewIdentity(githubrateevents.ProgramDispatch, "", processStarted)
		slog.Info("dispatch: publishing the process's GitHub API use every minute", "process", identity.Process, "deployment", identity.Deployment)
		// Per-process worker.
		gitHubRateStopped = runner.startTrackedJob(jobGitHubRatePublisher, func() {
			githubRatePass(busGitHubRate(natsClient), busGitHubRateReady(natsClient), gitHubCalls, rateScopes, identity,
				startup.githubRatePublications, nil, func() time.Time { return startup.exitDeadline }, slog.Default()).Run(rates)
		})
	} else {
		// No message takes what the counter's accumulator holds, so it takes nothing.
		gitHubCalls.SetAccumulator(nil, false)
	}
	startup.stopGitHubRate = func() {
		stopRates()
		waitForJob(gitHubRateStopped)
	}
	startup.recordGitHubRead = recordGitHubRead
	startup.gitHubReadCopy = gitHubReadCopy
	startup.sweeper = sweeper
}

// mergeGroupCancelClient is the merge-group cancel's own App client, built through
// githubapp.NewCancelClient for boot.CancelApp only when boot.MergeGroupCancels names an entry, on
// limits, the GitHub rate limits every process shares, and counted, the process's one count of its
// calls to GitHub; nil otherwise, so a process with the cancel off holds no cancel client, starts
// no cancel worker and makes no call as the cancel App. It is apart from the API's client
// (appCtx.GitHub()), the cancel worker is its one reader, and building it sends nothing.
// Its tokens register on counted under the cancel App's installation, not the primary App's.
// runRateReading lists only the primary App's installations, so those counts are not printed
// there; the cancel worker's "dispatch: merge group cancel request" lines report its calls and
// their rate headers.
func (boot *bootConfig) mergeGroupCancelClient(limits githubapp.Limits, counted *githubrate.Counter) (*githubapp.CancelClient, error) {
	if len(boot.MergeGroupCancels) == 0 {
		return nil, nil
	}
	return githubapp.NewCancelClient(boot.CancelApp, boot.GitHubAPIBase, githubapp.WithLimits(limits), githubapp.WithRateCounter(counted))
}

func mergeBotRepositories(modes mergebot.Modes, window []string) []string {
	return slices.DeleteFunc(slices.Clone(window), func(repo string) bool { return modes.Of(repo) == mergebot.ModeOff })
}
