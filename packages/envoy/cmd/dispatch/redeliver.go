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
	if natsClient == nil {
		return nil, nil
	}
	limits := ratelimit.New(database.Pool)
	github, err := githubapp.New(app, apiBase, githubapp.WithLimits(limits))
	if err != nil || github == nil {
		return nil, err
	}
	open := func(ctx context.Context) (bus.KeyValue, error) {
		if !natsClient.Connected() {
			return bus.KeyValue{}, errors.New("NATS is not connected, so the sweep's state cannot be opened yet")
		}
		return redeliver.OpenState(ctx, natsClient.Connection(), natsClient.JS(), replicas)
	}
	return &redeliver.Sweeper{GitHub: github, Open: open, Limits: limits, Logger: slog.Default(), Pace: redeliveryPace}, nil
}

// stoppedMarkerWriter writes the stopped marker of a replica under DISPATCH_CI_LOOPS=intake to the
// sweep's bucket, made with replicas copies where it is absent (redeliver.OpenState), through the
// client's connection at the moment of each write, so a write after a reconnect goes through the
// connection the client holds then. It answers nil without NATS, which writes no marker.
func stoppedMarkerWriter(natsClient *bus.Client, replicas int) func(ctx context.Context, replica string, at time.Time) (uint64, error) {
	if natsClient == nil {
		return nil
	}
	return func(ctx context.Context, replica string, at time.Time) (uint64, error) {
		if !natsClient.Connected() {
			return 0, errors.New("NATS is not connected, so the stopped marker cannot be written yet")
		}
		kv, err := redeliver.OpenState(ctx, natsClient.Connection(), natsClient.JS(), replicas)
		if err != nil {
			return 0, err
		}
		return redeliver.WriteStopped(kv, replica, at)
	}
}

// redeliverWebhooks is the operator command over the same sweep: it lists the App webhook's
// failed deliveries since --since and, unless --dry-run, redelivers them under the running
// sweep's rules and records. It leaves the running sweep's cursor alone. It opens the database
// DATABASE_URL names, as the server does, for the GitHub rate limits every process shares, and
// migrates nothing. It connects to envoy.natsUrls as the nkey user NATS_NKEY_SEED_FILE (or
// NATS_NKEY_SEED) names and never runs envoy.natsSeed, so a run against a NATS that requires a
// user needs NATS_NKEY_SEED_FILE. Its client, a dry run's too, counts its JetStream API requests
// in a bank of the run's own, made before it connects, under the inbox prefix
// DISPATCH_NATS_INBOX_PREFIX names, and the run serves the bank on ENVOY_METRICS_ADDR, when that
// is set, until it returns, its final GitHub call included.
//
// Its sweep, --dry-run included, opens the redelivery bucket as the server's sweeper does
// (webhookSweeper, redeliver.OpenState), at the copies ENVOY_NATS_REPLICAS names. It reads that
// value through bus.ParseNATSReplicas, which takes a whole number from 1 to 5 and reads unset or
// blank as 1: any other value ends the command with exit 1, naming the setting and the value,
// before it connects to NATS. Run it with the server's value: a bucket it raises above that value
// stays there, since no open and no keeper lowers copies, and one it creates below it stays below
// until the server opens it or its keeper raises it (dispatchStreamOptions). The command runs no
// keeper of its own: it connects through bus.Connect, which starts none.
//
// A raise of the bucket that the NATS grant refuses, a grant without
// $JS.API.STREAM.UPDATE.KV_envoy_webhook_redelivery, ends at once, and the error the command
// prints carries `raise KV_envoy_webhook_redelivery: ENVOY_NATS_REPLICAS=<n>: ` and then the
// server's refusal (bus.EnsureKeyValue):
// `Permissions Violation for Publish to "$JS.API.STREAM.UPDATE.KV_envoy_webhook_redelivery"`.
// A raise the server leaves unanswered is a timeout, not a refusal, and names no setting: it is
// sent again until the open's hang guard passes, 36 s, and then ends naming the guard and
// `raise KV_envoy_webhook_redelivery: the update drew no answer when the wait ended`.
func redeliverWebhooks(ctx context.Context, args []string, env settingValues, out io.Writer) int {
	flags := flag.NewFlagSet("redeliver-webhooks", flag.ContinueOnError)
	flags.SetOutput(out)
	flags.Usage = func() {
		fmt.Fprintln(out, "usage: envoy-dispatch redeliver-webhooks --since <duration> [--dry-run]")
		fmt.Fprintln(out, "Opens the database DATABASE_URL names, for the GitHub rate limits every Dispatch process shares.")
		fmt.Fprintln(out, "Connects to envoy.natsUrls as the nkey user NATS_NKEY_SEED_FILE (or NATS_NKEY_SEED) names;")
		fmt.Fprintln(out, "it never runs envoy.natsSeed, so a run against a NATS that requires a user needs NATS_NKEY_SEED_FILE.")
		flags.PrintDefaults()
	}
	since := flags.Duration("since", 0, "list failed deliveries this far back (GitHub keeps 72h)")
	dryRun := flags.Bool("dry-run", false, "decide every delivery without requesting a redelivery or writing state")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if *since <= 0 {
		fmt.Fprintln(out, "redeliver-webhooks: --since is required, for example --since 72h")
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
	// The run's one lifetime and JetStream API bank, served before the database opens or anything
	// connects, so the bank counts the client's first request (redeliveryMetrics).
	met, apiBank := redeliveryMetrics()
	server, err := metrics.Serve(met, env.get("ENVOY_METRICS_ADDR"))
	if err != nil {
		fmt.Fprintf(out, "redeliver-webhooks: %v\n", err)
		return 1
	}
	if server != nil {
		defer server.Close()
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
	natsClient, err := bus.Connect(envoyConfig.Envoy.NatsURLs, bus.WithEnvironment(env.lookup), bus.WithJetStreamAPIBank(apiBank), natsInboxPrefix(env))
	if err != nil {
		fmt.Fprintf(out, "redeliver-webhooks: connect NATS: %v\n", err)
		return 1
	}
	defer natsClient.Close()
	// The App-hook sweep is the intake processor's once a replica under DISPATCH_CI_LOOPS=intake
	// writes the stopped marker, and this command writes the sweep's records with no lock, so it
	// refuses to run beside the marker, before it asks GitHub anything.
	if refusal := refuseBesideStoppedMarker(ctx, natsClient, replicas); refusal != "" {
		fmt.Fprintln(out, "redeliver-webhooks: "+refusal)
		return 1
	}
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
	sweeper, err := webhookSweeper(natsClient, database, app, gitHubAPIBase, replicas)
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

// refuseBesideStoppedMarker is why redeliver-webhooks refuses to run, "" where it may: the sweep's
// bucket holds the stopped marker (redeliver.StoppedKey), or the marker could not be read, which
// is refused too, since a run beside it would write the processor's records with no lock.
func refuseBesideStoppedMarker(ctx context.Context, natsClient *bus.Client, replicas int) string {
	kv, err := redeliver.OpenState(ctx, natsClient.Connection(), natsClient.JS(), replicas)
	if err != nil {
		return fmt.Sprintf("read the stopped marker: %v", err)
	}
	stopped, held, err := redeliver.ReadStopped(kv)
	switch {
	case err != nil:
		return err.Error()
	case held:
		return fmt.Sprintf("%s holds the stopped marker %q (written by %q at %s): the intake processor runs the App-hook sweep, so this command writes no record beside it",
			bus.WebhookRedeliveryBucket, redeliver.StoppedKey, stopped.Replica, stopped.At.Format(time.RFC3339))
	}
	return ""
}

// redeliveryMetrics is the registry redeliver-webhooks serves on ENVOY_METRICS_ADDR: the run's one
// lifetime and the JetStream API bank its client counts into (processAPIBank), which it answers
// for that client's connect options.
func redeliveryMetrics() (*metrics.Registry, *bus.JetStreamAPIBank) {
	met := metrics.New()
	return met, processAPIBank(met)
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
	fmt.Fprintf(out, "redeliver-webhooks: since=%s failed_attempts=%d deliveries=%d", report.Since.Format(time.RFC3339), report.Listed, len(report.Decisions))
	for _, outcome := range redeliver.Outcomes {
		if n := report.Count(outcome); n > 0 {
			fmt.Fprintf(out, " %s=%d", outcome, n)
		}
	}
	if !report.Complete {
		fmt.Fprint(out, " complete=false")
	}
	if !report.RateLimitedUntil.IsZero() {
		fmt.Fprintf(out, " rate_limited_until=%s", report.RateLimitedUntil.Format(time.RFC3339))
	}
	fmt.Fprintln(out)
}
