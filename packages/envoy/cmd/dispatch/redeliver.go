//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7179
//envoyboundary:allow handle bus.Client.JS dispatch://INFRA-7179
//envoyboundary:allow handle bus.Client.Conn dispatch://INFRA-7179
package main

import (
	"context"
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

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/natslayout"
)

const redeliveryPace = time.Second

const serverSweepAppID = 0

var errNATSClosed = errors.New("the NATS connection that holds the sweep's state is closed for good; run the command again")

func webhookSweeper(natsClient *bus.Client, database *store.Store, app *auth.AppConfig, apiBase string, replicas int, hook string, appID int64, counted *githubrate.Counter,
	conditional *githubapp.ConditionalReads) (*redeliver.Sweeper, error) {
	if natsClient == nil {
		return nil, nil
	}
	limits := ratelimit.New(database.Pool)
	options := []githubapp.Option{githubapp.WithLimits(limits), githubapp.WithRateCounter(counted), githubapp.WithConditionalReads(conditional)}
	var scope string
	if appID > 0 {
		options, scope = append(options, githubapp.WithAppIDScope(appID)), githubapp.AppIDScope(appID)
	}
	github, err := githubapp.New(app, apiBase, options...)
	if err != nil || github == nil {
		return nil, err
	}
	open := func(ctx context.Context) (bus.KeyValue, error) {
		if !natsClient.Connected() {
			return bus.KeyValue{}, errors.New("NATS is not connected, so the sweep's state cannot be opened yet")
		}
		return redeliver.OpenState(ctx, natsClient.Conn, natsClient.JS(), replicas)
	}
	return &redeliver.Sweeper{GitHub: github, Hook: hook, Open: open, AwaitNATS: natsClient.AwaitConnected, Limits: limits,
		ReportHold: github.ReportCallerHold(string(githubreads.WebhookRedelivery)), AppScope: scope, Logger: slog.Default(), Pace: redeliveryPace}, nil
}

func redeliveryHook(env settingValues) (string, error) {
	hook := strings.TrimSpace(env.get("DISPATCH_REDELIVERY_HOOK"))
	if hook == "" {
		return "", nil
	}
	if err := redeliver.ValidHook(hook); err != nil {
		return "", fmt.Errorf("DISPATCH_REDELIVERY_HOOK: %w", err)
	}
	return hook, nil
}

func redeliveryClient(environment func(string) (string, bool)) []bus.ConnectOption {
	return []bus.ConnectOption{bus.WithEnvironment(environment), bus.WithPromptReconnect(),
		bus.WithStoreReplies("KV_"+bus.WebhookRedeliveryBucket, natslayout.SharedReplies)}
}

func redeliverWebhooks(ctx context.Context, args []string, env settingValues, out io.Writer) int {
	flags := flag.NewFlagSet("redeliver-webhooks", flag.ContinueOnError)
	flags.SetOutput(out)
	flags.Usage = func() {
		fmt.Fprintln(out, "usage: envoy-dispatch redeliver-webhooks --since <duration> [--dry-run]")
		fmt.Fprintln(out, "       envoy-dispatch redeliver-webhooks --continuous")
		fmt.Fprintln(out, "Opens the database DATABASE_URL names, for the GitHub rate limits every Dispatch process shares")
		fmt.Fprintln(out, "and the lease --continuous takes.")
		fmt.Fprintln(out, "Connects to the NATS servers NATS_URLS names where it is set, else to envoy.natsUrls in")
		fmt.Fprintln(out, "${XDG_CONFIG_HOME:-~/.config}/legion/envoy.json, with the service token NATS_SERVICE_TOKEN_FILE")
		fmt.Fprintln(out, "names (or one minted for NATS_SERVICE_GOOGLE_AUDIENCE), else as the nkey user NATS_NKEY_SEED_FILE")
		fmt.Fprintln(out, "(or NATS_NKEY_SEED) names; a service variable set beside any other of these is an error. It never")
		fmt.Fprintln(out, "uses envoy.natsSeed, so a run against a NATS that requires a credential needs one of these variables or a credential in its URL.")
		fmt.Fprintln(out, "Decides only the deliveries of the hook DISPATCH_REDELIVERY_HOOK names; unset, the App hook's.")
		flags.PrintDefaults()
	}
	since := flags.Duration("since", 0, "list failed deliveries this far back (GitHub keeps 72h), then any stretch an earlier run left unfinished, back to that run's bound")
	dryRun := flags.Bool("dry-run", false, "decide deliveries without requesting a redelivery or writing sweep records (still opens the bucket and records GitHub rate limits)")
	continuous := flags.Bool("continuous", false, "make the server's own passes, one after the other, and exit 0 after the first complete one that leaves no claim running; no server sweeps meanwhile, and a run that is stopped exits 1 and leaves the rest to the next")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(out, "redeliver-webhooks: unexpected argument %q: a flag after it is not read\n", flags.Arg(0))
		return 2
	}
	if *continuous && (*since != 0 || *dryRun) {
		fmt.Fprintln(out, "redeliver-webhooks: --continuous takes neither --since nor --dry-run")
		return 2
	}
	if !*continuous && *since <= 0 {
		fmt.Fprintln(out, "redeliver-webhooks: --since is required, for example --since 72h")
		return 2
	}
	if err := refuseBlankFileSettings(env); err != nil {
		fmt.Fprintf(out, "redeliver-webhooks: %v\n", err)
		return 2
	}
	hook, err := redeliveryHook(env)
	if err != nil {
		fmt.Fprintf(out, "redeliver-webhooks: %v\n", err)
		return 2
	}
	databaseURL := strings.TrimSpace(env.get("DATABASE_URL"))
	if databaseURL == "" {
		fmt.Fprintln(out, "redeliver-webhooks: DATABASE_URL is required: the GitHub rate limits every process obeys live there")
		return 2
	}
	gitHubAPIBase := strings.TrimSpace(env.get("DISPATCH_GITHUB_API_BASE"))
	if gitHubAPIBase != "" {
		if err := gitHubAPIBaseRefusal(gitHubAPIBase); err != nil {
			fmt.Fprintf(out, "redeliver-webhooks: %v\n", err)
			return 2
		}
	}
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		fmt.Fprintf(out, "redeliver-webhooks: open database: %v\n", err)
		return 1
	}
	defer database.Pool.Close()
	envoyConfig, err := loadEnvoyConfig(env, config.LoadOptions{})
	if err != nil {
		fmt.Fprintf(out, "redeliver-webhooks: load envoy config: %v\n", err)
		return 1
	}
	replicas, err := natsReplicas(env)
	if err != nil {
		fmt.Fprintf(out, "redeliver-webhooks: %v\n", err)
		return 1
	}
	credential, err := subcommandBusCredential(env)
	if err != nil {
		fmt.Fprintf(out, "redeliver-webhooks: %v\n", err)
		return 1
	}
	natsClient, err := bus.Connect(envoyConfig.Envoy.NatsURLs, append(redeliveryClient(env.lookup), credential)...)
	if err != nil {
		fmt.Fprintf(out, "redeliver-webhooks: connect NATS: %v\n", err)
		return 1
	}
	defer natsClient.Close()
	dataDir, err := defaultDataDir()
	if err != nil {
		fmt.Fprintf(out, "redeliver-webhooks: resolve data dir: %v\n", err)
		return 1
	}
	app, _, err := loadAppCredentials(env, dataDir)
	switch {
	case err != nil:
		fmt.Fprintf(out, "redeliver-webhooks: load app credentials: %v\n", err)
		return 1
	case app == nil || app.PEM == "":
		fmt.Fprintln(out, "redeliver-webhooks: no GitHub App private key to sign with: set DISPATCH_APP_CLIENT_ID and DISPATCH_APP_PEM_B64")
		return 1
	}
	appID := app.ID
	if *continuous {
		appID = serverSweepAppID
	}
	sweeper, err := webhookSweeper(natsClient, database, app, gitHubAPIBase, replicas, hook, appID, nil, nil)
	if err != nil {
		fmt.Fprintf(out, "redeliver-webhooks: %v\n", err)
		return 1
	}
	sweeper.Logger = slog.New(slog.NewTextHandler(out, nil))
	if *continuous {
		if err := redeliverUntilComplete(ctx, sweeper, database, natsClient.Conn); err != nil {
			fmt.Fprintf(out, "redeliver-webhooks: %v\n", err)
			return 1
		}
		return 0
	}
	report, err := sweeper.Sweep(ctx, redeliver.Options{Since: time.Now().Add(-*since), DryRun: *dryRun})
	writeRedeliveryReport(out, report)
	if err != nil {
		fmt.Fprintf(out, "redeliver-webhooks: %v\n", err)
		return 1
	}
	if !report.RateLimitedUntil.IsZero() {
		fmt.Fprintf(out, "redeliver-webhooks: GitHub rate-limited the App; no sweep asks it anything before %s\n", report.RateLimitedUntil.Format(time.RFC3339))
		return 1
	}
	return 0
}

func redeliverUntilComplete(ctx context.Context, sweeper *redeliver.Sweeper, database *store.Store, conn *nats.Conn) error {
	callers, err := database.Pool.Leases()
	if err != nil {
		return err
	}
	leases, err := callers.For("webhook redelivery")
	if err != nil {
		return err
	}
	sweeper.GitHubReads = githubreads.NewAttempts(database.Pool).Record
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, end := untilClosed(ctx, conn)
	defer end()
	if err := sweeper.RunUntilComplete(ctx, leases); err != nil {
		return context.Cause(ctx)
	}
	return nil
}

func untilClosed(ctx context.Context, conn *nats.Conn) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	closed := conn.StatusChanged(nats.CLOSED)
	go func() {
		select {
		case <-closed:
			cancel(errNATSClosed)
		case <-ctx.Done():
		}
	}()
	if conn.IsClosed() {
		cancel(errNATSClosed)
	}
	return ctx, func() {
		cancel(nil)
		conn.RemoveStatusListener(closed)
	}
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
