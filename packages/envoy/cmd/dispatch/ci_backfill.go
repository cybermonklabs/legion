package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const ciBackfillUserAgent = "envoy-dispatch-ci-backfill"

func ciBackfillClient(environment func(string) (string, bool)) []bus.ConnectOption {
	return []bus.ConnectOption{bus.WithEnvironment(environment), bus.WithName("dispatch-ci-backfill"), bus.WithPromptReconnect()}
}

func ciBackfill(ctx context.Context, args []string, env settingValues, out, errOut io.Writer) int {
	return runCIBackfill(ctx, args, env, out, errOut, clock.Real(), nil)
}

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
	redeliveryHookSetting, err := redeliveryHook(env)
	if err != nil {
		fmt.Fprintf(errOut, "ci-backfill: %v\n", err)
		return 2
	}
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
	credential, err := subcommandBusCredential(env)
	if err != nil {
		fmt.Fprintf(errOut, "ci-backfill: %v\n", err)
		return 1
	}
	natsClient, err := bus.Connect(envoyConfig.Envoy.NatsURLs, append(ciBackfillClient(env.lookup), credential)...)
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
	// The backfill's App calls hold for an App limit the listener's webhook redelivery sweep still
	// owes Dispatch, which the process's watch of the sweep's hold carries (githubapp.WithAppHolds),
	// as they obeyed the sweep's App limit on main, where Dispatch's sweep wrote it to the shared
	// limits before its refusal returned.
	limits := ratelimit.New(database.Pool)
	github, err := githubapp.New(app, gitHubAPIBase, githubapp.WithLimits(limits), githubapp.WithRateCounter(counter),
		githubapp.WithUserAgent(ciBackfillUserAgent), githubapp.WithHTTPClient(&http.Client{Transport: wire}),
		githubapp.WithAppHolds(newListenerAppHolds(ctx, natsClient, limits, redeliveryHookSetting, nil)))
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
			durable: bus.DispatchCINotificationsDurable,
			copyBoundary: func(ctx context.Context) (uint64, int64, error) {
				stream, err := natsClient.CIStreamInfo(ctx, cievidence.CopiesStream)
				return stream.LastSeq, stream.Epoch, err
			},
			answerBoundary: func(ctx context.Context) (uint64, int64, error) {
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
