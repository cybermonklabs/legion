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
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

// redeliveryPace spaces redelivery requests a second apart, as GitHub's REST best practices ask of
// a large number of POSTs: 60 a minute, 300 of the 900 points a minute GitHub's secondary limit
// allows an endpoint.
const redeliveryPace = time.Second

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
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
// with (githubreads.Begin); the operator command passes nil.
func webhookSweeper(natsClient *bus.Client, database *store.Store, app *auth.AppConfig, apiBase string, replicas int, hook string, appID int64, counted *githubrate.Counter) (*redeliver.Sweeper, error) {
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// webhookSweeper builds the redelivery sweep for the App whose key Dispatch holds, its state in a
// bucket of replicas copies (ENVOY_NATS_REPLICAS). It returns nil when there is no key to sign with
// (the endpoints take only an App JWT) or no NATS for its state. The sweep's KV bucket is opened by
// the first sweep that finds the client connected, not here: the client connects in the background
// (serverBus), and a bus that is down at boot must not stop the boot. A sweep before then is
// skipped and logged as failed. Its App client and its own backoff obey the GitHub rate limits
// every process shares, in the database's github_rate_limits. The client counts no call for the
// rate reading: every call the sweep makes is the App's JWT's, which GitHub charges to no
// installation.
func webhookSweeper(natsClient *bus.Client, database *store.Store, app *auth.AppConfig, apiBase string, replicas int) (*redeliver.Sweeper, error) {
=======
// storeFullRefusalsMetric counts each write of Dispatch's own that a full store refused
// (bus.ErrStoreFull), by store, the store's stream as bus.FullStoreName names it: the webhook
// redelivery sweep's writes to envoy_webhook_redelivery (redeliver.Sweeper.StoreFullRefusals),
// each logged once and tried again by the sweep after it. It is a counter apart from the outbox's
// publish failures, whose full-stream forwards are their own reason, stream_full, and carries the
// label the listener's envoy_listener_store_full_refusals_total carries, so one refusal alert
// reads both.
const storeFullRefusalsMetric = "envoy_dispatch_store_full_refusals_total"

// newStoreFullRefusals registers envoy_dispatch_store_full_refusals_total on met.
func newStoreFullRefusals(met *metrics.Registry) *metrics.Counter {
	return met.NewCounter(storeFullRefusalsMetric,
		"Writes of Dispatch's own a full store refused (bus.ErrStoreFull), by store, its stream as the store's fill series names it (KV_envoy_webhook_redelivery): the webhook redelivery sweep's, each logged once and tried again by the sweep after it")
}

// webhookSweeper builds the redelivery sweep for the App whose key Dispatch holds, its state in the
// bucket the provisioning step made (redeliver.OpenState). It returns nil when there is no key to sign with
// (the endpoints take only an App JWT) or no NATS for its state. The sweep's KV bucket is opened by
// the first sweep that finds the client connected, not here: the client connects in the background
// (serverBus), and a bus that is down at boot must not stop the boot. A sweep before then is
// skipped and logged as failed. Its App client and its own backoff obey the GitHub rate limits
// every process shares, in the database's github_rate_limits. The client counts no call for the
// rate reading: every call the sweep makes is the App's JWT's, which GitHub charges to no
// installation.
func webhookSweeper(natsClient *bus.Client, database *store.Store, app *auth.AppConfig, apiBase string) (*redeliver.Sweeper, error) {
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	if natsClient == nil {
		return nil, nil
	}
	limits := ratelimit.New(database.Pool)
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
		return redeliver.OpenState(ctx, natsClient.Conn, natsClient.JS())
	}
	return &redeliver.Sweeper{GitHub: github, Hook: hook, Open: open, Limits: limits, AppScope: scope, Logger: slog.Default(), Pace: redeliveryPace}, nil
}

// redeliveryHook reads DISPATCH_REDELIVERY_HOOK, the hook whose state the sweep keeps: blank keeps
// the bucket's unprefixed keys, the state of whichever App's sweep ran with no hook before, and
// any other value is refused, naming the setting, unless redeliver.ValidHook takes it. The server
// and redeliver-webhooks each read it.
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

// redeliverWebhooks is the operator command over the same sweep: it lists the App webhook's
// failed deliveries since --since and, unless --dry-run, redelivers them under the running
// sweep's rules and records, those of the hook DISPATCH_REDELIVERY_HOOK names. Then it reads any
// stretch an earlier run left unfinished at its cap or its first page, back to that run's own
// bound, as far as the 72 hours GitHub keeps, a dry run included; a run that is not a dry run keeps
// where it stops in turn. It leaves the running sweep's cursor and listing progress alone. It
// opens the database DATABASE_URL names, as the server does, for the GitHub rate limits every
// process shares, and migrates nothing. It connects to envoy.natsUrls with the credential
// bus.Connect reads from its environment: the service token NATS_SERVICE_TOKEN_FILE names, or one
// minted for NATS_SERVICE_GOOGLE_AUDIENCE, else the nkey user NATS_NKEY_SEED_FILE (or
// NATS_NKEY_SEED) names. It never runs envoy.natsSeed, so a run against a NATS that requires a
// credential needs one of them.
//
// Its sweep, --dry-run included, opens the redelivery bucket as the server's sweeper does
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// (webhookSweeper, redeliver.OpenState), at the copies ENVOY_NATS_REPLICAS names. It reads that
// value through bus.ParseNATSReplicas, which takes a whole number from 1 to 5 and reads unset or
// blank as 1: any other value ends the command with exit 1, naming the setting and the value,
// before it connects to NATS. Run it with the server's value: a bucket it raises above that value
// stays there, since no open lowers copies, and one it creates below it stays below until the
// server opens it (webhookSweeper). Neither the command nor the server runs a keeper for the
// bucket: both connect through bus.Connect, which starts none.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// (webhookSweeper, redeliver.OpenState), at the copies ENVOY_NATS_REPLICAS names. It reads that
// value through bus.ParseNATSReplicas, which takes a whole number from 1 to 5 and reads unset or
// blank as 1: any other value ends the command with exit 1, naming the setting and the value,
// before it connects to NATS. Run it with the server's value: a bucket it raises above that value
// stays there, since no open and no keeper lowers copies, and one it creates below it stays below
// until the server opens it or its keeper raises it (dispatchStreamOptions). The command runs no
// keeper of its own: it connects through bus.Connect, which starts none.
=======
// (webhookSweeper, redeliver.OpenState): the bucket the provisioning step made
// (`envoy-infra topology apply`), opened through bus.OpenKeyValueAtStart, which makes and changes
// nothing, so the command reads no ENVOY_NATS_REPLICAS. A bucket the server does not hold ends
// the command with exit 1, and the error it prints carries
// `redeliver-webhooks: open envoy_webhook_redelivery KV bucket: ` and then
// `KV_envoy_webhook_redelivery STREAM.INFO: bucket is missing; no listener creates it: ` and the
// commands that make it (bus.ErrBucketMissing).
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
//
// An open that the NATS grant refuses, a grant without
// $JS.API.STREAM.INFO.KV_envoy_webhook_redelivery, ends at once with exit 1, and the error the
// command prints carries `KV_envoy_webhook_redelivery STREAM.INFO: ` and then
// `bus: NATS denied the publish to "$JS.API.STREAM.INFO.KV_envoy_webhook_redelivery": `
// (bus.ErrPublishDenied), `nats: permissions violation: ` (nats.ErrPermissionViolation) and the
// server's refusal:
// `Permissions Violation for Publish to "$JS.API.STREAM.INFO.KV_envoy_webhook_redelivery"`.
// A lookup the server leaves unanswered is a timeout, not a refusal: it is sent again until the
// open's hang guard passes, 36 s, and then ends naming
// `KV_envoy_webhook_redelivery STREAM.INFO: <n> sends drew no answer when the wait ended` and
// the guard, `the start's hang guard passed after 36s`.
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
	// Before anything connects, as the server refuses it at boot (gitHubAPIBaseRefusal).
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
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	sweeper, err := webhookSweeper(natsClient, database, app, gitHubAPIBase, replicas, hook, app.ID, nil)
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	sweeper, err := webhookSweeper(natsClient, database, app, gitHubAPIBase, replicas)
=======
	sweeper, err := webhookSweeper(natsClient, database, app, gitHubAPIBase)
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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

// writeRedeliveryReport writes report to out: a table of its decisions, then one summary line. A
// decision's GUID, event and action are GitHub's text, so the table shows each as
// githubapp.ShownBody shows it.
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
