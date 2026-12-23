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
	"strings"
	"text/tabwriter"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const redeliveryPace = time.Second

// webhookSweeper builds the redelivery sweep for the App whose key Dispatch holds, its state in a
// bucket of replicas copies (ENVOY_NATS_REPLICAS) under hook (DISPATCH_REDELIVERY_HOOK,
// redeliver.Sweeper.Hook). It returns nil when there is no key to sign with (the endpoints take
// only an App JWT) or no NATS for its state. The sweep's KV bucket is opened by the first sweep
// that finds the client connected, not here: the client connects in the background (serverBus),
// and a bus that is down at boot must not stop the boot. A sweep before then is skipped and logged
// as failed. Its App client and its own backoff obey the GitHub rate limits every process shares,
// in the database's github_rate_limits: under the process's primary App scope when appID is zero,
// as the server's sweep is, and under that App's own (githubapp.AppIDScope) otherwise, as
// redeliver-webhooks is when DISPATCH_APP_ID names its App, since it can run for another App than
// the server's own and that App's limits must hold neither the server's calls nor its sweep.
// counted is the process's one count of its calls to GitHub, which the sweep's client counts on
// (nil counts none): the server passes it, and it counts every call of the sweep under the App,
// since each is the App's JWT's, and under the caller kind webhook_redelivery its pass tags it
// with (githubreads.Begin); the operator command passes nil. lanes are the process's GitHub GraphQL
// lanes (ratelimit.New), which the server passes; the operator command passes none, since the
// sweep's every call is an App JWT's REST call and takes no GraphQL slot.
func webhookSweeper(natsClient *bus.Client, database *store.Store, app *auth.AppConfig, apiBase string, replicas int, hook string, appID int64, counted *githubrate.Counter,
	lanes *ratelimit.GraphQLLanes) (*redeliver.Sweeper, error) {
	if natsClient == nil {
		return nil, nil
	}
	limits := ratelimit.New(database.Pool, lanes)
	options := []githubapp.Option{githubapp.WithLimits(limits), githubapp.WithRateCounter(counted)}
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
	return &redeliver.Sweeper{GitHub: github, Hook: hook, Open: open, Limits: limits,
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

func redeliverWebhooks(ctx context.Context, args []string, env settingValues, out io.Writer) int {
	flags := flag.NewFlagSet("redeliver-webhooks", flag.ContinueOnError)
	flags.SetOutput(out)
	flags.Usage = func() {
		fmt.Fprintln(out, "usage: envoy-dispatch redeliver-webhooks --since <duration> [--dry-run]")
		fmt.Fprintln(out, "Opens the database DATABASE_URL names, for the GitHub rate limits every Dispatch process shares.")
		fmt.Fprintln(out, "Connects to envoy.natsUrls with the service token NATS_SERVICE_TOKEN_FILE names (or one minted for")
		fmt.Fprintln(out, "NATS_SERVICE_GOOGLE_AUDIENCE), else as the nkey user NATS_NKEY_SEED_FILE (or NATS_NKEY_SEED) names;")
		fmt.Fprintln(out, "it never runs envoy.natsSeed, so a run against a NATS that requires a credential needs one of them.")
		fmt.Fprintln(out, "Decides only the deliveries of the hook DISPATCH_REDELIVERY_HOOK names; unset, the App hook's.")
		flags.PrintDefaults()
	}
	since := flags.Duration("since", 0, "list failed deliveries this far back (GitHub keeps 72h), then any stretch an earlier run left unfinished, back to that run's bound")
	dryRun := flags.Bool("dry-run", false, "decide every delivery without requesting a redelivery or writing state")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if *since <= 0 {
		fmt.Fprintln(out, "redeliver-webhooks: --since is required, for example --since 72h")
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
	replicas, err := bus.ParseNATSReplicas(env.get(bus.ReplicasEnvVar))
	if err != nil {
		fmt.Fprintf(out, "redeliver-webhooks: %v\n", err)
		return 1
	}
	natsClient, err := bus.Connect(envoyConfig.Envoy.NatsURLs, bus.WithEnvironment(env.lookup))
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
	if err != nil {
		fmt.Fprintf(out, "redeliver-webhooks: load app credentials: %v\n", err)
		return 1
	}
	sweeper, err := webhookSweeper(natsClient, database, app, gitHubAPIBase, replicas, hook, app.ID, nil, nil)
	if err != nil {
		fmt.Fprintf(out, "redeliver-webhooks: %v\n", err)
		return 1
	}
	if sweeper == nil {
		fmt.Fprintln(out, "redeliver-webhooks: no GitHub App private key (DISPATCH_APP_PEM_B64) to sign with")
		return 1
	}
	sweeper.Logger = slog.New(slog.NewTextHandler(out, nil))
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
