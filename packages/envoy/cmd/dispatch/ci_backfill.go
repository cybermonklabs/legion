package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"sync/atomic"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const ciBackfillUserAgent = "envoy-dispatch-ci-backfill"

var backfillHeadPattern = regexp.MustCompile(`^(` + refs.GitHubOwnerPattern + `/` + refs.GitHubNamePattern + `)@(.+)$`)

func ciBackfillClient(environment func(string) (string, bool)) []bus.ConnectOption {
	return []bus.ConnectOption{bus.WithEnvironment(environment), bus.WithName("dispatch-ci-backfill"), bus.WithPromptReconnect()}
}

// connectCIBackfill connects the command to NATS as the server does, over envoyConfig's servers
// with the credential env names.
func connectCIBackfill(env settingValues, envoyConfig *config.EnvoyConfig, natsLog *slog.Logger) (*bus.Client, error) {
	credential, err := subcommandBusCredential(env)
	if err != nil {
		return nil, err
	}
	natsClient, err := bus.Connect(envoyConfig.Envoy.NatsURLs, append(ciBackfillClient(env.lookup), credential, bus.WithLogger(natsLog))...)
	if err != nil {
		return nil, fmt.Errorf("connect NATS: %w", err)
	}
	return natsClient, nil
}

func ciBackfill(ctx context.Context, args []string, env settingValues, out, errOut io.Writer) int {
	return runCIBackfill(ctx, args, env, out, errOut, clock.Real(), http.DefaultTransport.(*http.Transport).Clone(), slog.Default())
}

func runCIBackfill(ctx context.Context, args []string, env settingValues, out, errOut io.Writer, clk clock.Clock, network http.RoundTripper, natsLog *slog.Logger) int {
	flags := flag.NewFlagSet("ci-backfill", flag.ContinueOnError)
	flags.SetOutput(errOut)
	flags.Usage = func() {
		fmt.Fprintln(errOut, "usage: envoy-dispatch ci-backfill [--hours HH-HH] [--statuses-only] [--pause-at N] [--resume-below N] [--no-event-store]")
		fmt.Fprintln(errOut, "       envoy-dispatch ci-backfill --needed")
		fmt.Fprintln(errOut, "       envoy-dispatch ci-backfill --needed=all [--pause-at N] [--resume-below N] [--no-event-store]")
		fmt.Fprintln(errOut, "       envoy-dispatch ci-backfill --head OWNER/REPO@SHA")
		fmt.Fprintln(errOut, "       envoy-dispatch ci-backfill --compare")
		fmt.Fprintln(errOut, "Reads the CI of each head that no backfill has covered since the latest activation, and of each covered head whose record is not whole, and publishes it on the CI lane.")
		fmt.Fprintln(errOut, "It permits ci-lane serve once it has read the head of every open pull request, and for each open issue the newest commit that it merged in each repository.")
		fmt.Fprintln(errOut, "Opens DATABASE_URL, NATS as the server does, and signs as the App DISPATCH_APP_CLIENT_ID and DISPATCH_APP_PEM_B64 name.")
		fmt.Fprintln(errOut, "One backfill runs at a time: a second one reads nothing and exits 2, or 0 with --needed.")
		fmt.Fprintln(errOut, "A run that reads many commits pauses while the event store, which reads the same stream, is behind; --needed and --head do not.")
		fmt.Fprintln(errOut, "With --compare it writes no record, and names each place where the record of an open pull request's head differs from GitHub; its App calls hold for an App limit the listener's webhook redelivery sweep still owes Dispatch.")
		fmt.Fprintln(errOut, "--compare also runs where NATS is not configured or does not connect; then its App calls go out one at a time, and the first refusal holds the rest.")
		flags.PrintDefaults()
	}
	hours := flags.String("hours", "", "send only in these UTC hours of each day, HH-HH; every hour where it is not given")
	statusesOnly := flags.Bool("statuses-only", false, "read only the status lists of the open pull requests' current heads whose record holds a row and is not whole, after a recorded lane gap")
	scope := backfillEveryHead
	flags.BoolFunc("needed", "read only the merged commits that open issues need and that events do not complete, and nothing before ci-lane serve; with --needed=all every such commit that no backfill has covered, also those of closed issues with a check that CI proves, and before ci-lane serve too; permits nothing, and takes no other flag, but --needed=all takes --pause-at, --resume-below and --no-event-store", func(value string) error {
		switch value {
		case "true":
			scope = backfillNeededByOpen
		case "all":
			scope = backfillNeededByAll
		default:
			return errors.New("want --needed or --needed=all")
		}
		return nil
	})
	var head *backfillHead
	flags.Func("head", "read this commit alone, however old it is, as `OWNER/REPO@SHA`; permits nothing, and takes no other flag", func(value string) error {
		named := backfillHeadPattern.FindStringSubmatch(value)
		if named == nil || !commitid.Valid(named[2]) {
			return errors.New("want OWNER/REPO@SHA with the whole commit id: " + commitid.Words)
		}
		head = &backfillHead{repo: named[1], sha: named[2]}
		return nil
	})
	compare := flags.Bool("compare", false, "write nothing, compare the record of every open pull request's head with GitHub, and exit 1 where they differ; takes no other flag")
	var limits eventStoreLimits
	flags.Uint64Var(&limits.pausedAt, "pause-at", eventStorePausedAt, "pause when the event store has not acknowledged `N` messages")
	flags.Uint64Var(&limits.goesOnUnder, "resume-below", eventStoreGoesOnUnder, fmt.Sprintf("go on once the event store has fewer than `N` messages to acknowledge, %d or more", eventStoreGoesOnUnderAtLeast))
	noEventStore := flags.Bool("no-event-store", false, "do not pause for the event store: only for an installation where nothing reads the consumer "+bus.ClickHouseDurable)
	if err := flags.Parse(args); err != nil {
		return 2
	}
	window, err := parseBackfillWindow(*hours)
	if err != nil {
		fmt.Fprintf(errOut, "ci-backfill: %v\n", err)
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintf(errOut, "ci-backfill: unexpected argument %q\n", flags.Arg(0))
		return 2
	}
	others, limited := flags.NFlag()-1, false
	flags.Visit(func(f *flag.Flag) {
		ofPause := f.Name == "pause-at" || f.Name == "resume-below"
		limited = limited || ofPause
		if scope == backfillNeededByAll && (ofPause || f.Name == "no-event-store") {
			others--
		}
	})
	if (*compare || head != nil || scope != backfillEveryHead) && others > 0 {
		fmt.Fprintln(errOut, "ci-backfill: --needed, --head OWNER/REPO@SHA and --compare each take no other flag, but --needed=all takes --pause-at, --resume-below and --no-event-store")
		return 2
	}
	if limited && *noEventStore {
		fmt.Fprintln(errOut, "ci-backfill: --pause-at and --resume-below are for a run that pauses, and --no-event-store switches the pause off")
		return 2
	}
	if err := limits.refusal(); err != nil {
		fmt.Fprintf(errOut, "ci-backfill: %v\n", err)
		return 2
	}
	if *statusesOnly {
		scope = backfillStatuses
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
		err = fmt.Errorf("load NATS configuration: %w", err)
	}
	if *compare {
		// The comparison's App calls hold for an App limit the listener's sweep still owes Dispatch,
		// as the backfill's do below, which its own App holds carry over NATS (newCompareAppHolds).
		// As on main, it also runs where NATS is not configured or does not connect: then its App
		// calls go out blind, one at a time, and the first refusal holds the process.
		var natsClient *bus.Client
		if err == nil {
			natsClient, err = connectCIBackfill(env, envoyConfig, natsLog)
		}
		if err != nil {
			fmt.Fprintf(errOut, "ci-backfill: %v; the comparison's App calls go out one at a time, with no watch of the webhook redelivery hold\n", err)
		} else {
			defer natsClient.Close()
		}
		return runCICompare(ctx, databaseURL, app, gitHubAPIBase, natsClient, redeliveryHookSetting, out, errOut, clk, network)
	}
	if err != nil {
		fmt.Fprintf(errOut, "ci-backfill: %v\n", err)
		return 1
	}
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		fmt.Fprintf(errOut, "ci-backfill: open database: %v\n", err)
		return 1
	}
	defer database.Pool.Close()
	natsClient, err := connectCIBackfill(env, envoyConfig, natsLog)
	if err != nil {
		fmt.Fprintf(errOut, "ci-backfill: %v\n", err)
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
	rateLimits := ratelimit.New(database.Pool)
	github, err := githubapp.New(app, gitHubAPIBase, githubapp.WithLimits(rateLimits), githubapp.WithRateCounter(counter),
		githubapp.WithUserAgent(ciBackfillUserAgent), githubapp.WithHTTPClient(&http.Client{Transport: wire}),
		githubapp.WithAppHolds(newListenerAppHolds(ctx, natsClient, rateLimits, redeliveryHookSetting, nil)))
	if err != nil {
		fmt.Fprintf(errOut, "ci-backfill: %v\n", err)
		return 1
	}
	if github == nil {
		fmt.Fprintln(errOut, "ci-backfill: no GitHub App private key (DISPATCH_APP_PEM_B64) to sign with")
		return 1
	}
	run := &ciBackfillRun{
		pool: database.Pool, github: github, wire: wire, pace: &backfillPace{clock: clk, window: window},
		scope: scope, onlyHead: head, calls: calls.Load, out: out, err: errOut,
		lane: newBackfillLane(natsClient), noEventStore: *noEventStore, gate: eventStoreGate{limits: limits},
	}
	return run.run(ctx)
}

func newBackfillLane(client *bus.Client) backfillLane {
	return backfillLane{
		durable: lanerepair.AnswersDurable,
		copyBoundary: func(ctx context.Context) (uint64, int64, error) {
			stream, err := client.CIStreamInfo(ctx, cievidence.CopiesStream)
			return stream.LastSeq, stream.Epoch, err
		},
		stream: client.NotificationStreamInfo,
		eventStore: func(ctx context.Context) (bus.CIConsumerState, error) {
			return client.CIConsumerInfo(ctx, bus.ClickHouseDurable)
		},
		publish: func(ctx context.Context, room backfillRoom, subject string, r lanerepair.Read, f lanerepair.Fields) (uint64, []string, error) {
			acks, ids, err := (&lanerepair.Publisher{Bus: client, Room: room}).PublishIDs(ctx, subject, r, f)
			var last uint64
			for _, ack := range acks {
				last = max(last, ack.Sequence)
			}
			return last, ids, err
		},
	}
}
