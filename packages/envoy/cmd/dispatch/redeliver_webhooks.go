package main

import (
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/redeliver"
)

const redeliverWebhooksUsage = `usage: envoy-dispatch redeliver-webhooks --since <duration> [--dry-run]
       envoy-dispatch redeliver-webhooks --continuous
Runs the webhook redelivery sweep in this process, with or without a Dispatch server: it decides
admission and records GitHub rate limits and reads in the database DATABASE_URL names, as the
server decides them for the listener, and keeps the sweep's state in the webhook redelivery bucket
the listener made, on the NATS servers NATS_URLS or envoy.natsUrls in
${XDG_CONFIG_HOME:-~/.config}/legion/envoy.json names, with the credential the server uses.
Signs as the App DISPATCH_APP_CLIENT_ID and DISPATCH_APP_PEM_B64 name.
Decides only the deliveries of the hook DISPATCH_REDELIVERY_HOOK names; unset, the App hook's.
`

// localRedelivery answers the sweep's requests to Dispatch (redeliver.DispatchService) in this
// process, from the database, as the server's webhook redelivery service answers the listener's
// (redeliveryAuthority.handle), so a sweep runs while no Dispatch server does, as main's
// envoy-dispatch redeliver-webhooks ran. Before each admission it carries an App limit the
// listener's sweep still owes Dispatch into the database (appHolds), so the admission holds the
// sweep under it as under a limit the server recorded.
type localRedelivery struct {
	authority redeliveryAuthority
	appHolds  githubapp.AppHolds
}

func (l localRedelivery) RequestDispatchRedelivery(ctx context.Context, request bus.DispatchRedeliveryRequest) (bus.DispatchRedeliveryAnswer, error) {
	if request.Operation == bus.RedeliveryAdmit && l.appHolds != nil {
		bounded, cancel := context.WithTimeout(ctx, githubapp.AppHoldsTimeout)
		_, err := l.appHolds(bounded)
		cancel()
		if err != nil {
			return bus.DispatchRedeliveryAnswer{}, fmt.Errorf("read the App limit the listener's sweep owes Dispatch: %w", err)
		}
	}
	answer, err := l.authority.handle(ctx, request)
	answer.OK = err == nil
	return answer, err
}

func redeliverWebhooks(ctx context.Context, args []string, env settingValues, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("redeliver-webhooks", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() {
		fmt.Fprint(stderr, redeliverWebhooksUsage)
		flags.PrintDefaults()
	}
	since := flags.Duration("since", 0, "list failed deliveries this far back (GitHub keeps 72h)")
	dryRun := flags.Bool("dry-run", false, "decide deliveries without requesting a redelivery, writing sweep records or saving a backoff (still opens the bucket and records GitHub rate limits)")
	continuous := flags.Bool("continuous", false, "make the listener's passes under its hook lease, one after the other, and exit 0 after the first complete one that leaves no claim running; the listener sweeps none meanwhile, and a run that is stopped exits 1")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "redeliver-webhooks: unexpected argument %q: a flag after it is not read\n", flags.Arg(0))
		return 2
	}
	if *continuous && (*since != 0 || *dryRun) {
		fmt.Fprintln(stderr, "redeliver-webhooks: --continuous takes neither --since nor --dry-run")
		return 2
	}
	if !*continuous && *since <= 0 {
		fmt.Fprintln(stderr, "redeliver-webhooks: --since is required, for example --since 72h")
		return 2
	}
	if err := refuseBlankFileSettings(env, settings()); err != nil {
		fmt.Fprintf(stderr, "redeliver-webhooks: %v\n", err)
		return 2
	}
	hook, err := redeliveryHook(env)
	if err != nil {
		fmt.Fprintf(stderr, "redeliver-webhooks: %v\n", err)
		return 2
	}
	databaseURL := strings.TrimSpace(env.get("DATABASE_URL"))
	if databaseURL == "" {
		fmt.Fprintln(stderr, "redeliver-webhooks: DATABASE_URL is required: the GitHub rate limits every process obeys live there")
		return 2
	}
	gitHubAPIBase := strings.TrimSpace(env.get("DISPATCH_GITHUB_API_BASE"))
	if gitHubAPIBase != "" {
		if err := gitHubAPIBaseRefusal(gitHubAPIBase); err != nil {
			fmt.Fprintf(stderr, "redeliver-webhooks: %v\n", err)
			return 2
		}
	}
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		fmt.Fprintf(stderr, "redeliver-webhooks: open database: %v\n", err)
		return 1
	}
	defer database.Pool.Close()
	envoyConfig, err := loadEnvoyConfig(env, config.LoadOptions{})
	if err != nil {
		fmt.Fprintf(stderr, "redeliver-webhooks: load envoy config: %v\n", err)
		return 1
	}
	credential, err := subcommandBusCredential(env)
	if err != nil {
		fmt.Fprintf(stderr, "redeliver-webhooks: %v\n", err)
		return 1
	}
	natsClient, err := bus.Connect(envoyConfig.Envoy.NatsURLs, bus.WithEnvironment(env.lookup), bus.WithName("dispatch-redeliver-webhooks"),
		bus.WithPromptReconnect(), credential)
	if err != nil {
		fmt.Fprintf(stderr, "redeliver-webhooks: connect NATS: %v\n", err)
		return 1
	}
	defer natsClient.Close()
	for deadline := time.Now().Add(30 * time.Second); !natsClient.Connected(); {
		if time.Now().After(deadline) {
			fmt.Fprintln(stderr, "redeliver-webhooks: NATS did not connect within 30 s")
			return 1
		}
		time.Sleep(100 * time.Millisecond)
	}
	dataDir, err := defaultDataDir()
	if err != nil {
		fmt.Fprintf(stderr, "redeliver-webhooks: resolve data dir: %v\n", err)
		return 1
	}
	app, _, err := loadAppCredentials(env, dataDir)
	switch {
	case err != nil:
		fmt.Fprintf(stderr, "redeliver-webhooks: load app credentials: %v\n", err)
		return 1
	case app == nil || app.PEM == "":
		fmt.Fprintln(stderr, "redeliver-webhooks: no GitHub App private key to sign with: set DISPATCH_APP_CLIENT_ID and DISPATCH_APP_PEM_B64")
		return 1
	}
	open := openRedeliveryBucket(natsClient)
	if _, err := open(ctx); err != nil {
		if bus.BucketMissing(err) {
			fmt.Fprintln(stderr, "redeliver-webhooks: no webhook redelivery bucket: start the listener with webhook redelivery on, which makes it")
		} else {
			fmt.Fprintf(stderr, "redeliver-webhooks: open the webhook redelivery bucket: %v\n", err)
		}
		return 1
	}
	limits := ratelimit.New(database.Pool)
	appHolds := newListenerAppHolds(natsClient, limits, hook, nil)
	// As main's command: a manual run obeys and records the configured App's own limit scope, and a
	// continuous run makes the server's passes, under the App's shared scope.
	options := []githubapp.Option{githubapp.WithLimits(limits), githubapp.WithAppHolds(appHolds)}
	if !*continuous && app.ID > 0 {
		options = append(options, githubapp.WithAppIDScope(app.ID))
	}
	github, err := githubapp.New(app, gitHubAPIBase, options...)
	if err != nil || github == nil {
		fmt.Fprintf(stderr, "redeliver-webhooks: the App client: %v\n", err)
		return 1
	}
	logger := slog.New(logging.NewCloudHandler(stderr))
	sweeper := &redeliver.Sweeper{
		GitHub: github,
		Dispatch: localRedelivery{appHolds: appHolds, authority: redeliveryAuthority{
			hook: hook, appID: app.ID, limits: limits, attempts: githubreads.NewAttempts(database.Pool),
		}},
		Hook:        hook,
		Gate:        *continuous,
		EventWait:   2 * redeliver.Interval,
		Open:        open,
		AwaitNATS:   natsClient.AwaitConnected,
		Logger:      logger,
		ReportHold:  github.ReportCallerHold(string(githubreads.WebhookRedelivery)),
		Clock:       clock.Real(),
		Pace:        time.Second,
		ListingPace: 200 * time.Millisecond,
		HoldBackoff: redeliver.HoldBackoff,
	}
	if *continuous {
		sweeper.Holder = "dispatch-redeliver-webhooks/" + rand.Text()
		runCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := sweeper.RunUntilComplete(runCtx, redeliver.Interval); err != nil {
			if cause := context.Cause(runCtx); cause != nil && !errors.Is(cause, context.Canceled) {
				err = cause
			}
			fmt.Fprintf(stderr, "redeliver-webhooks: %v\n", err)
			return 1
		}
		return 0
	}
	report, err := sweeper.SweepSince(ctx, *since, *dryRun)
	writeRedeliveryReport(stdout, report)
	if err != nil {
		fmt.Fprintf(stderr, "redeliver-webhooks: %v\n", err)
		return 1
	}
	if !report.RateLimitedUntil.IsZero() {
		fmt.Fprintf(stderr, "redeliver-webhooks: GitHub rate-limited the App; no sweep asks it anything before %s\n", report.RateLimitedUntil.Format(time.RFC3339))
		return 1
	}
	return 0
}

func writeRedeliveryReport(out io.Writer, report redeliver.Report) {
	table := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "DELIVERED_AT\tGUID\tDELIVERY_ID\tEVENT\tREPOSITORY_ID\tSTATUS\tATTEMPTS\tOUTCOME")
	for _, decision := range report.Decisions {
		event := githubapp.ShownBody(decision.Event)
		if decision.Action != "" {
			event += "." + githubapp.ShownBody(decision.Action)
		}
		fmt.Fprintf(table, "%s\t%s\t%d\t%s\t%d\t%d\t%d\t%s\n",
			decision.DeliveredAt.Format(time.RFC3339), githubapp.ShownBody(decision.GUID), decision.DeliveryID, event,
			decision.RepositoryID, decision.StatusCode, decision.Attempts, decision.Outcome)
	}
	_ = table.Flush()
	fmt.Fprintf(out, "redeliver-webhooks: since=%s failed_attempts=%d deliveries=%d listing_requests=%d deliveries_in_window=%d app_calls=%d",
		report.Since.Format(time.RFC3339), report.Listed, len(report.Decisions), report.ListingRequests, report.DeliveriesInWindow, report.AppCalls)
	if report.AppRate.HasRemaining {
		fmt.Fprintf(out, " rate_remaining=%d", report.AppRate.Remaining)
	}
	if report.AppRate.HasLimit {
		fmt.Fprintf(out, " rate_limit=%d", report.AppRate.Limit)
	}
	for _, outcome := range redeliver.Outcomes {
		if n := report.Count(outcome); n > 0 {
			fmt.Fprintf(out, " %s=%d", outcome, n)
		}
	}
	if n := report.Count(redeliver.WouldRedeliver); n > 0 {
		fmt.Fprintf(out, " %s=%d", redeliver.WouldRedeliver, n)
	}
	if !report.Complete {
		fmt.Fprint(out, " complete=false")
	}
	if report.BudgetStop {
		fmt.Fprint(out, " budget_stop=true")
	}
	if !report.RateLimitedUntil.IsZero() {
		fmt.Fprintf(out, " rate_limited_until=%s", report.RateLimitedUntil.Format(time.RFC3339))
	}
	fmt.Fprintln(out)
}
