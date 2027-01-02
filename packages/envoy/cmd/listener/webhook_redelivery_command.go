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

	"github.com/sjawhar/envoy/fileerr"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/redeliver"
	"github.com/sjawhar/envoy/natscred"
)

const redeliverWebhooksCommand = "redeliver-webhooks"

var errRedeliveryNATSClosed = errors.New("the NATS connection that holds the sweep's state is closed for good; run the command again")

func redeliveryClientOptions(lookup func(string) (string, bool)) []bus.ConnectOption {
	return []bus.ConnectOption{bus.WithEnvironment(lookup), bus.WithPromptReconnect(), bus.WithName("envoy-listener " + redeliverWebhooksCommand)}
}

// runRedeliverWebhooks is the redeliver-webhooks command. natsLog is its NATS client's logger: nil,
// the process's default logger, for the deployed command, and a logger the test owns for a test that
// runs it in-process, as Dispatch's commands take theirs (#15035).
func runRedeliverWebhooks(ctx context.Context, args []string, lookup func(string) (string, bool), out io.Writer, natsLog *slog.Logger) int {
	flags := flag.NewFlagSet(redeliverWebhooksCommand, flag.ContinueOnError)
	flags.SetOutput(out)
	flags.Usage = func() {
		fmt.Fprintln(out, "usage: envoy-listener redeliver-webhooks --since <duration> [--dry-run]")
		fmt.Fprintln(out, "       envoy-listener redeliver-webhooks --continuous")
		fmt.Fprintln(out, "Uses the listener's NATS credentials and webhook redelivery settings.")
		fmt.Fprintln(out, "Reads NATS_URLS or envoy.natsUrls in ${XDG_CONFIG_HOME:-~/.config}/legion/envoy.json.")
		fmt.Fprintln(out, "Each page listed spends one request from the App's GitHub REST budget.")
		flags.PrintDefaults()
	}
	since := flags.Duration("since", 0, "list failed deliveries this far back (GitHub keeps 72h)")
	dryRun := flags.Bool("dry-run", false, "report decisions without requesting redelivery or writing sweep records (still opens the bucket and records GitHub rate limits)")
	continuous := flags.Bool("continuous", false, "continue the listener's sweep under its hook lease until a complete pass leaves no claim running")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintf(out, "redeliver-webhooks: unexpected argument %q: a flag after it is not read\n", flags.Arg(0))
		return 2
	}
	if *continuous {
		incompatible := false
		flags.Visit(func(f *flag.Flag) { incompatible = incompatible || f.Name != "continuous" })
		if incompatible {
			fmt.Fprintln(out, "redeliver-webhooks: --continuous takes neither --since nor --dry-run")
			return 2
		}
	} else if *since <= 0 {
		fmt.Fprintln(out, "redeliver-webhooks: --since is required, for example --since 72h")
		return 2
	}
	for _, name := range []string{
		webhookRedeliveryKeyEnv, webhookRedeliveryKeyFileEnv,
		natscred.NkeySeedEnvVar, natscred.NkeySeedFileEnvVar,
		natscred.ServiceTokenFileEnvVar, natscred.ServiceGoogleAudienceEnvVar,
	} {
		if value, set := lookup(name); set && strings.TrimSpace(value) == "" {
			fmt.Fprintf(out, "redeliver-webhooks: %s is set but empty\n", name)
			return 2
		}
	}
	getenv := func(name string) string {
		value, _ := lookup(name)
		return value
	}
	settings, err := webhookRedeliverySetting(getenv)
	if err != nil {
		fmt.Fprintf(out, "redeliver-webhooks: %v\n", err)
		return 1
	}
	if settings == nil {
		fmt.Fprintf(out, "redeliver-webhooks: %s=on is required\n", webhookRedeliveryEnv)
		return 1
	}
	replicaSetting := strings.TrimSpace(getenv(bus.ReplicasEnvVar))
	if strings.HasPrefix(replicaSetting, "+") {
		fmt.Fprintf(out, "redeliver-webhooks: invalid %s %q: want a whole number of copies from 1 to %d\n", bus.ReplicasEnvVar, replicaSetting, bus.MaxReplicas)
		return 1
	}
	replicas, err := bus.ParseNATSReplicas(replicaSetting)
	if err != nil {
		fmt.Fprintf(out, "redeliver-webhooks: %v\n", err)
		return 1
	}
	var urls []string
	if raw, set := lookup("NATS_URLS"); set {
		urls, err = config.NATSURLs(raw)
		if err != nil {
			fmt.Fprintf(out, "redeliver-webhooks: NATS_URLS %v (expected a comma-separated list of NATS URLs)\n", err)
			return 1
		}
	} else {
		cfg, err := config.Load(lookup, config.LoadOptions{})
		if err != nil {
			fmt.Fprintf(out, "redeliver-webhooks: load envoy config: %v\n", err)
			return 1
		}
		urls = cfg.Envoy.NatsURLs
	}
	if len(urls) == 0 {
		fmt.Fprintln(out, "redeliver-webhooks: set NATS_URLS or envoy.natsUrls in envoy.json")
		return 1
	}
	logger := slog.New(slog.NewTextHandler(out, nil))
	credential, err := redeliveryNATSCredential(lookup)
	if err != nil {
		fmt.Fprintf(out, "redeliver-webhooks: connect NATS: %v\n", err)
		return 1
	}
	client, err := bus.Connect(urls, append(redeliveryClientOptions(lookup), credential, bus.WithLogger(natsLog))...)
	if err != nil {
		fmt.Fprintf(out, "redeliver-webhooks: connect NATS: %v\n", err)
		return 1
	}
	defer client.Close()
	sweeper := newWebhookRedeliverySweeper(settings, client, replicas, logger)
	sweeper.Dispatch = client
	if *continuous {
		sweeper.Holder = redeliverWebhooksCommand + "/" + id.New()
		if err := runRedeliveryContinuously(ctx, sweeper, client.Conn); err != nil {
			fmt.Fprintf(out, "redeliver-webhooks: %v\n", err)
			return 1
		}
		return 0
	}
	sweeper.Gate = false
	report, err := sweeper.SweepSince(ctx, *since, *dryRun)
	writeRedeliveryReport(out, report)
	if err != nil {
		fmt.Fprintf(out, "redeliver-webhooks: %v\n", err)
		return 1
	}
	if !report.RateLimitedUntil.IsZero() {
		fmt.Fprintf(out, "redeliver-webhooks: GitHub rate-limited the App until %s\n", report.RateLimitedUntil.Format(time.RFC3339))
		return 1
	}
	return 0
}

func runRedeliveryContinuously(ctx context.Context, sweeper *redeliver.Sweeper, conn *nats.Conn) error {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	closed := conn.StatusChanged(nats.CLOSED)
	defer conn.RemoveStatusListener(closed)
	go func() {
		select {
		case <-closed:
			cancel(errRedeliveryNATSClosed)
		case <-ctx.Done():
		}
	}()
	if conn.IsClosed() {
		cancel(errRedeliveryNATSClosed)
	}
	if err := sweeper.RunUntilComplete(ctx, listenerWebhookRedeliveryInterval); err != nil {
		if cause := context.Cause(ctx); cause != nil {
			return cause
		}
		return err
	}
	return nil
}

func redeliveryNATSCredential(lookup func(string) (string, bool)) (bus.DialOption, error) {
	credential := natscred.EnvironmentCredential(lookup)
	file, fromFile := lookup(natscred.NkeySeedFileEnvVar)
	if !fromFile || !credential.StaticUser() {
		return bus.WithProcessCredential(credential)
	}
	seed, err := os.ReadFile(strings.TrimSpace(file))
	if err != nil {
		return nil, fmt.Errorf("%s names a file that cannot be read (%s), and %s is not read in its place",
			natscred.NkeySeedFileEnvVar, fileerr.Class(err), natscred.NkeySeedEnvVar)
	}
	value := strings.TrimSpace(string(seed))
	if value == "" {
		return nil, fmt.Errorf("%s names a file that is empty, and %s is not read in its place",
			natscred.NkeySeedFileEnvVar, natscred.NkeySeedEnvVar)
	}
	return bus.WithProcessCredential(natscred.Credential{Seed: value, SeedVariable: natscred.NkeySeedFileEnvVar})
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
