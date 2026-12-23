//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ciBackfillUserAgent is the User-Agent of every request the backfill sends, token mints included
// (githubapp.WithUserAgent), so a fake GitHub that also serves the server counts its calls apart.
const ciBackfillUserAgent = "envoy-dispatch-ci-backfill"

// ciBackfill is `envoy-dispatch ci-backfill`, an operator's command the server never runs: it reads
// from GitHub the CI of each head someone can still ask about whose record holds no row or is not
// whole, and publishes each object it read on the CI lane for the CI intake to apply, within the
// hours and the allowance the operator's readings give (plan D15). It writes no table of the
// record, and keeps no store, queue or timer between runs.
func ciBackfill(ctx context.Context, args []string, env settingValues, out, errOut io.Writer) int {
	return runCIBackfill(ctx, args, env, out, errOut, clock.Real(), nil)
}

// runCIBackfill is ciBackfill on clk, which the window and the pace read and wait on, with network
// the transport its GitHub client sends through (a clone of Go's default where it is nil).
func runCIBackfill(ctx context.Context, args []string, env settingValues, out, errOut io.Writer, clk clock.Clock, network http.RoundTripper) int {
	flags := flag.NewFlagSet("ci-backfill", flag.ContinueOnError)
	flags.SetOutput(errOut)
	flags.Usage = func() {
		fmt.Fprintln(errOut, "usage: envoy-dispatch ci-backfill --steady-hour <owner>=<core_used> [--steady-hour …] [--hours HH-HH] [--statuses-only]")
		fmt.Fprintln(errOut, "Reads the CI of each head whose record holds no row or is not whole and publishes it on the CI lane.")
		fmt.Fprintln(errOut, "Opens DATABASE_URL, NATS as the server does, and signs as the App DISPATCH_APP_CLIENT_ID and DISPATCH_APP_PEM_B64 name.")
		fmt.Fprintln(errOut, "Run one backfill at a time, and start none within 60 minutes of the previous run's last call.")
		flags.PrintDefaults()
	}
	readings := steadyHours{}
	flags.Var(readings, "steady-hour", "an installation's busiest steady hour, <owner>=<core_used> (docs/site/src/content/docs/dispatch/server/ci-backfill.md); one for each installation whose heads the run reads")
	hours := flags.String("hours", "", "send only in these UTC hours of each day, HH-HH; every hour where it is not given")
	statusesOnly := flags.Bool("statuses-only", false, "read only the status lists of the open pull requests' current heads whose record holds a row and is not whole, after a recorded lane gap")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	window, err := parseBackfillWindow(*hours)
	if err != nil {
		fmt.Fprintf(errOut, "ci-backfill: %v\n", err)
		return 2
	}
	if flags.NArg() != 0 || len(readings) == 0 {
		fmt.Fprintln(errOut, "ci-backfill: give --steady-hour <owner>=<core_used> for each installation, and no other argument")
		return 2
	}
	databaseURL := strings.TrimSpace(env.get("DATABASE_URL"))
	if databaseURL == "" {
		fmt.Fprintln(errOut, "ci-backfill: DATABASE_URL is required")
		return 2
	}
	// Before anything connects, as the server refuses it at boot (gitHubAPIBaseRefusal).
	gitHubAPIBase := strings.TrimSpace(env.get("DISPATCH_GITHUB_API_BASE"))
	if gitHubAPIBase != "" {
		if err := gitHubAPIBaseRefusal(gitHubAPIBase); err != nil {
			fmt.Fprintf(errOut, "ci-backfill: %v\n", err)
			return 2
		}
	}
	dataDir, err := defaultDataDir()
	if err != nil {
		fmt.Fprintf(errOut, "ci-backfill: resolve data dir: %v\n", err)
		return 1
	}
	app, _, err := loadAppCredentials(env, dataDir)
	if err != nil {
		fmt.Fprintf(errOut, "ci-backfill: load app credentials: %v\n", err)
		return 1
	}
	envoyConfig, err := loadEnvoyConfig(env, config.LoadOptions{})
	if err != nil {
		fmt.Fprintf(errOut, "ci-backfill: load NATS configuration: %v\n", err)
		return 1
	}
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		fmt.Fprintf(errOut, "ci-backfill: open database: %v\n", err)
		return 1
	}
	defer database.Pool.Close()
	natsClient, err := bus.Connect(envoyConfig.Envoy.NatsURLs, bus.WithEnvironment(env.lookup), bus.WithName("dispatch-ci-backfill"))
	if err != nil {
		fmt.Fprintf(errOut, "ci-backfill: connect NATS: %v\n", err)
		return 1
	}
	defer natsClient.Close()
	counter := githubrate.NewCounter()
	var calls atomic.Int64
	counter.SetRecorder(func(call githubrate.Call) {
		if call.Caller == ciBackfillCaller {
			calls.Add(1)
		}
	})
	wire := newBackfillWire(network, clk)
	github, err := githubapp.New(app, gitHubAPIBase, githubapp.WithLimits(ratelimit.New(database.Pool)), githubapp.WithRateCounter(counter),
		githubapp.WithUserAgent(ciBackfillUserAgent), githubapp.WithHTTPClient(&http.Client{Transport: wire}))
	if err != nil {
		fmt.Fprintf(errOut, "ci-backfill: %v\n", err)
		return 1
	}
	if github == nil {
		fmt.Fprintln(errOut, "ci-backfill: no GitHub App private key (DISPATCH_APP_PEM_B64) to sign with")
		return 1
	}
	publisher := &lanerepair.Publisher{Bus: natsClient}
	run := &ciBackfillRun{
		pool: database.Pool, github: github, wire: wire, pace: &backfillPace{clock: clk, window: window},
		readings: readings, statusesOnly: *statusesOnly, calls: calls.Load, out: out, err: errOut,
		lane: backfillLane{
			durable: bus.DispatchCIDurable,
			boundary: func(ctx context.Context) (uint64, int64, error) {
				stream, err := natsClient.NotificationStreamInfo(ctx)
				return stream.LastSeq, stream.Epoch, err
			},
			publish: func(ctx context.Context, subject string, r lanerepair.Read, f lanerepair.Fields) (uint64, []string, error) {
				acks, ids, err := publisher.PublishIDs(ctx, subject, r, f)
				var last uint64
				for _, ack := range acks {
					last = max(last, ack.Sequence)
				}
				return last, ids, err
			},
		},
	}
	return run.run(ctx)
}
