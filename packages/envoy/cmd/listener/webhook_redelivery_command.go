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
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/redeliver"
)

const redeliverWebhooksCommand = "redeliver-webhooks"

func runRedeliverWebhooks(ctx context.Context, args []string, getenv func(string) string, out io.Writer) int {
	flags := flag.NewFlagSet(redeliverWebhooksCommand, flag.ContinueOnError)
	flags.SetOutput(out)
	flags.Usage = func() {
		fmt.Fprintln(out, "usage: envoy-listener redeliver-webhooks --since <duration> [--dry-run]")
		fmt.Fprintln(out, "Connects to NATS_URLS with the listener's NATS credentials and webhook redelivery settings.")
		fmt.Fprintln(out, "Each page listed spends one request from the App's GitHub REST budget.")
		flags.PrintDefaults()
	}
	since := flags.Duration("since", 0, "list failed deliveries this far back (GitHub keeps 72h)")
	dryRun := flags.Bool("dry-run", false, "report decisions without requesting redelivery or writing sweep records (still opens the bucket and records GitHub rate limits)")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *since <= 0 {
		fmt.Fprintln(out, "redeliver-webhooks: --since is required, for example --since 72h")
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintf(out, "redeliver-webhooks: unexpected arguments %q\n", flags.Args())
		return 2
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
	replicas, err := bus.ParseNATSReplicas(getenv(bus.ReplicasEnvVar))
	if err != nil {
		fmt.Fprintf(out, "redeliver-webhooks: %v\n", err)
		return 1
	}
	urls := strings.FieldsFunc(getenv("NATS_URLS"), func(r rune) bool { return r == ',' })
	if len(urls) == 0 {
		fmt.Fprintln(out, "redeliver-webhooks: NATS_URLS is required")
		return 1
	}
	lookup := func(name string) (string, bool) {
		value := getenv(name)
		return value, value != ""
	}
	logger := slog.New(slog.NewTextHandler(out, nil))
	client, err := bus.Connect(urls, bus.WithEnvironment(lookup), bus.WithName("envoy-listener "+redeliverWebhooksCommand))
	if err != nil {
		fmt.Fprintf(out, "redeliver-webhooks: connect NATS: %v\n", err)
		return 1
	}
	defer client.Close()
	sweeper := newWebhookRedeliverySweeper(settings, client, replicas, logger)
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
