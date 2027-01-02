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

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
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
on the NATS servers NATS_URLS or envoy.natsUrls in ${XDG_CONFIG_HOME:-~/.config}/legion/envoy.json
names, with the credential the server uses. Where no listener made the bucket, it makes it with
the listener's ENVOY_NATS_REPLICAS copies (unset, 1), and it raises a bucket that has fewer.
--continuous keeps the listener's gate open from this process, as the server does, so it sweeps
while no server runs, and hands the earlier sweep's lease back as it ends; it ends on SIGINT,
SIGTERM, or once NATS closes its connection for good.
Signs as the App DISPATCH_APP_CLIENT_ID and DISPATCH_APP_PEM_B64 name.
Decides only the deliveries of the hook DISPATCH_REDELIVERY_HOOK names; unset, the App hook's.
`

var errRedeliveryNATSClosed = errors.New("the NATS connection that holds the sweep's state is closed for good; run the command again")

// localRedelivery answers the sweep's requests to Dispatch (redeliver.DispatchService) in this
// process, from the database, as the server's webhook redelivery service answers the listener's
// (redeliveryAuthority.handle), so a sweep runs while no Dispatch server does, as main's
// envoy-dispatch redeliver-webhooks ran. Before each admission it reads the App holds (appHolds),
// whose watch of the sweep's hold carries an App limit the listener's sweep still owes Dispatch
// into the database, so the admission holds the sweep under it as under a limit the server
// recorded; a hold the App holds answer (one this process met or carried, whose record may not
// have landed) holds the admission too.
type localRedelivery struct {
	authority redeliveryAuthority
	appHolds  githubapp.AppHolds
}

func (l localRedelivery) RequestDispatchRedelivery(ctx context.Context, request bus.DispatchRedeliveryRequest) (bus.DispatchRedeliveryAnswer, error) {
	var processHeld *githubapp.RateLimitError
	if request.Operation == bus.RedeliveryAdmit && l.appHolds != nil {
		admitted, err := l.appHolds(ctx)
		if admitted.Release != nil {
			admitted.Release()
		}
		if !errors.As(err, &processHeld) || !processHeld.Held {
			processHeld = nil
			if err != nil {
				return bus.DispatchRedeliveryAnswer{}, fmt.Errorf("read the App limit the listener's sweep owes Dispatch: %w", err)
			}
		}
	}
	answer, err := l.authority.handle(ctx, request)
	if err == nil && processHeld != nil && processHeld.Wait > answer.Wait {
		answer.Held, answer.Wait, answer.Until = true, processHeld.Wait, time.Now().Add(processHeld.Wait)
	}
	answer.OK = err == nil
	return answer, err
}

// KeepsOwedAppHolds is true where the command reports no App limit in the App's github_rate message,
// which only a server publishes: the sweep then leaves the limits it forwards owed in the
// listener's bucket, for the server's carry to report (redeliver.OwedAppHoldKeeper).
func (l localRedelivery) KeepsOwedAppHolds() bool { return l.authority.report == nil }

func redeliverWebhooks(ctx context.Context, args []string, env settingValues, stdout, stderr io.Writer, natsLog *slog.Logger) int {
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
	replicas, err := redeliveryReplicas(env)
	if err != nil {
		fmt.Fprintf(stderr, "redeliver-webhooks: %v\n", err)
		return 1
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
		bus.WithPromptReconnect(), credential, bus.WithLogger(natsLog))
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
	// As main's command ensured the bucket at each open (redeliver.OpenState), this one makes it
	// where no listener did, with the listener's replica setting, and raises one with fewer copies.
	open := ensureRedeliveryBucket(natsClient, replicas)
	if _, err := open(ctx); err != nil {
		fmt.Fprintf(stderr, "redeliver-webhooks: open the webhook redelivery bucket: %v\n", err)
		return 1
	}
	limits := ratelimit.New(database.Pool)
	logger := slog.New(logging.NewCloudHandler(stderr))
	// The command's App holds and its carry run in one process, so they share when a carry first
	// read each App limit (redeliver.Sightings).
	sightings := &redeliver.Sightings{}
	sweeper, err := localSweeper(ctx, natsClient, database.Pool, limits, app, gitHubAPIBase, hook, open, *continuous, logger, sightings)
	if err != nil {
		fmt.Fprintf(stderr, "redeliver-webhooks: %v\n", err)
		return 1
	}
	if *continuous {
		callers, err := database.Pool.Leases()
		if err != nil {
			fmt.Fprintf(stderr, "redeliver-webhooks: %v\n", err)
			return 1
		}
		leases, err := callers.For(jobs[jobRedeliveryGate].callers[0])
		if err != nil {
			fmt.Fprintf(stderr, "redeliver-webhooks: %v\n", err)
			return 1
		}
		carry := newHoldCarry(natsClient, limits, hook)
		carry.logger, carry.sightings = logger, sightings
		gate := newRedeliveryGate(leases, carry)
		gate.logger = logger
		sweeper.Holder = "dispatch-redeliver-webhooks/" + rand.Text()
		if err := redeliverUntilComplete(ctx, sweeper, gate, natsClient.Conn); err != nil {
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

// redeliveryReplicas is the listener's replica setting (ENVOY_NATS_REPLICAS), read as the
// listener's redeliver-webhooks reads it: unset, one copy.
func redeliveryReplicas(env settingValues) (int, error) {
	setting, _ := env.lookup(bus.ReplicasEnvVar)
	setting = strings.TrimSpace(setting)
	if strings.HasPrefix(setting, "+") {
		return 0, fmt.Errorf("invalid %s %q: want a whole number of copies from 1 to %d", bus.ReplicasEnvVar, setting, bus.MaxReplicas)
	}
	return bus.ParseNATSReplicas(setting)
}

// ensureRedeliveryBucket opens the webhook redelivery bucket as the listener's sweep does
// (redeliver.OpenState): it makes it where it is missing and raises it to replicas copies.
func ensureRedeliveryBucket(natsClient *bus.Client, replicas int) func(context.Context) (bus.KeyValue, error) {
	return func(ctx context.Context) (bus.KeyValue, error) {
		conn := natsClient.ConnectedConn()
		if conn == nil {
			return bus.KeyValue{}, errNATSNotConnected
		}
		return redeliver.OpenState(ctx, conn, natsClient.JS(), replicas)
	}
}

// localSweeper is the sweep envoy-dispatch redeliver-webhooks runs: the listener's sweep of hook
// over the bucket open opens, whose requests to Dispatch this process answers from the database
// (localRedelivery). As main's command: a manual run obeys and records the configured App's own
// limit scope, and a continuous run makes the server's passes, under the App's shared scope, and
// waits for the listener's gate (redeliverUntilComplete keeps it open). Its App holds watch the
// sweep's hold for as long as ctx lasts (newSightedAppHolds), and measure a limit's age from the
// first read of it in sightings, which the command's carry shares.
func localSweeper(ctx context.Context, natsClient *bus.Client, pool *store.Pool, limits *ratelimit.Store, app *auth.AppConfig,
	apiBase, hook string, open func(context.Context) (bus.KeyValue, error), continuous bool, logger *slog.Logger,
	sightings *redeliver.Sightings) (*redeliver.Sweeper, error) {
	appHolds := newSightedAppHolds(ctx, natsClient, limits, hook, nil, sightings)
	options := []githubapp.Option{githubapp.WithLimits(limits), githubapp.WithAppHolds(appHolds)}
	if !continuous && app.ID > 0 {
		options = append(options, githubapp.WithAppIDScope(app.ID))
	}
	github, err := githubapp.New(app, apiBase, options...)
	if err != nil {
		return nil, fmt.Errorf("the App client: %w", err)
	}
	if github == nil {
		return nil, errors.New("the App client: no GitHub App private key to sign with")
	}
	return &redeliver.Sweeper{
		GitHub: github,
		Dispatch: localRedelivery{appHolds: appHolds, authority: redeliveryAuthority{
			hook: hook, appID: app.ID, limits: limits, attempts: githubreads.NewAttempts(pool),
		}},
		Hook:        hook,
		Gate:        continuous,
		EventWait:   2 * redeliver.Interval,
		Open:        open,
		AwaitNATS:   natsClient.AwaitConnected,
		Logger:      logger,
		ReportHold:  github.ReportCallerHold(string(githubreads.WebhookRedelivery)),
		Clock:       clock.Real(),
		Pace:        time.Second,
		ListingPace: 200 * time.Millisecond,
		HoldBackoff: redeliver.HoldBackoff,
	}, nil
}

// redeliverUntilComplete makes sweeper's passes until one completes, as main's command did, while
// gate keeps the listener's gate open from this process, as the server's worker keeps it
// (redeliveryGate): it takes the earlier sweep's lease where no server holds it, so the passes go
// out while no Dispatch server runs, and hands the lease back as the run ends. Main's command took
// the sweep's database lease itself in the same way. The first pass waits until the gate is open
// (awaitGate). The run ends on SIGINT or SIGTERM, and once NATS closes conn for good
// (errRedeliveryNATSClosed), as main's did. A hand-back that fails, or a lease the gate lost or gave
// up with its fence in place and did not hand back before the run ended, fails the run, naming the
// command that hands the lease back (envoy-dispatch redelivery-handoff), so the operator sees that
// the listener's passes stay fenced.
func redeliverUntilComplete(ctx context.Context, sweeper *redeliver.Sweeper, gate *redeliveryGate, conn *natsgo.Conn) (err error) {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	closed := conn.StatusChanged(natsgo.CLOSED)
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
	gateCtx, stopGate := context.WithCancel(ctx)
	go gate.run(gateCtx)
	defer func() {
		stopGate()
		<-gate.stopped
		err = errors.Join(err, gate.handBackErr)
	}()
	err = awaitGate(ctx, gate.carry.open, sweeper.Hook)
	if err == nil {
		err = sweeper.RunUntilComplete(ctx, redeliver.Interval)
	}
	if err != nil {
		if cause := context.Cause(ctx); cause != nil && !errors.Is(cause, context.Canceled) {
			return cause
		}
		return err
	}
	return nil
}

const gateAwaitPoll = 250 * time.Millisecond

// awaitGate waits until hook's gate in the bucket open opens is open to a sweep
// (redeliver.GateState.Open), whichever process keeps it, so that a continuous run's first pass
// is not gated: after a gated pass the run waits a whole interval before the next
// (redeliver.Sweeper.RunUntilComplete). It reads the gate once each gateAwaitPoll.
func awaitGate(ctx context.Context, open func(context.Context) (bus.KeyValue, error), hook string) error {
	for {
		if kv, err := open(ctx); err == nil {
			if gate, _, err := redeliver.ReadGate(kv, hook); err == nil && gate.Open(time.Now()) {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(gateAwaitPoll):
		}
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
