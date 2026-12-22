package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func resultsHistoryFill(ctx context.Context, args []string, env settingValues, stdout, stderr io.Writer) int {
	const name = "results-history-fill"
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(stderr)
	since := flags.Duration("since", 30*24*time.Hour, "include merges this far back on the first run; resumes use the stored bound")
	limit := flags.Int("limit", 240, "maximum number of keys to complete in this invocation, separate from the shared GitHub send allowance")
	flags.Usage = func() {
		fmt.Fprintln(stderr, "usage: envoy-dispatch results-history-fill [--since <duration>] [--limit <keys>]")
		fmt.Fprintln(stderr, "Uses the server's DATABASE_URL and GitHub App credentials. Does not apply migrations.")
		fmt.Fprintln(stderr, "Rerun after a pause to resume from the saved position.")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *since <= 0 || *limit <= 0 || flags.NArg() != 0 {
		flags.Usage()
		return 2
	}
	databaseURL := strings.TrimSpace(env.get("DATABASE_URL"))
	if databaseURL == "" {
		fmt.Fprintln(stderr, name+": DATABASE_URL is required")
		return 2
	}
	apiBase := strings.TrimSpace(env.get("DISPATCH_GITHUB_API_BASE"))
	if apiBase != "" {
		if err := gitHubAPIBaseRefusal(apiBase); err != nil {
			fmt.Fprintf(stderr, "%s: %v\n", name, err)
			return 2
		}
	}
	dataDir, err := defaultDataDir()
	if err != nil {
		fmt.Fprintf(stderr, "%s: resolve data directory: %v\n", name, err)
		return 1
	}
	app, _, err := loadAppCredentials(env, dataDir)
	if err != nil {
		fmt.Fprintf(stderr, "%s: load GitHub App credentials: %v\n", name, err)
		return 1
	}
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		fmt.Fprintf(stderr, "%s: open database: %v\n", name, err)
		return 1
	}
	defer database.Pool.Close()

	counter := githubrate.NewCounter()
	var mu sync.Mutex
	sends := make(map[string]int)
	counter.SetRecorder(func(call githubrate.Call) {
		if call.Caller == githubrate.ResultsHistoryFillCaller {
			mu.Lock()
			sends[call.Installation]++
			mu.Unlock()
		}
	})
	// Use the primary App scope, exactly as the server's delivery writer does.
	client, err := githubapp.New(app, apiBase, githubapp.WithLimits(ratelimit.New(database.Pool)), githubapp.WithRateCounter(counter))
	if err != nil {
		fmt.Fprintf(stderr, "%s: open GitHub App client: %v\n", name, err)
		return 1
	}
	if client == nil {
		fmt.Fprintln(stderr, name+": the server's GitHub App private key is required")
		return 1
	}
	progress, err := delivery.FillResultsHistory(ctx, database.Pool, client, events.NewBroker(), nil, time.Now().Add(-*since), *limit, 40*time.Second)
	fmt.Fprintf(stdout, "%s: phase=%q repo=%q number=%d commit=%q since=%q completed=%d exhausted=%t\n",
		name, progress.Phase, progress.Repo, progress.Number, progress.Commit, progress.Since.Format(time.RFC3339), progress.Completed, progress.Exhausted)
	// A GitHub cache join can return at its own deadline while the shared
	// lookup finishes. Take a snapshot rather than reading its recorder's map.
	mu.Lock()
	counts := maps.Clone(sends)
	mu.Unlock()
	installations := make([]string, 0, len(counts))
	for installation := range counts {
		installations = append(installations, installation)
	}
	slices.Sort(installations)
	for _, installation := range installations {
		fmt.Fprintf(stdout, "%s: caller=%s installation=%q sends=%d\n", name, githubrate.ResultsHistoryFillCaller, installation, counts[installation])
	}
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", name, err)
		_, held := githubapp.AsRateLimit(err)
		if errors.Is(err, githubapp.ErrResultsRepairBudgetExhausted) || errors.Is(err, ratelimit.ErrResultsRepairActive) || held {
			fmt.Fprintln(stderr, name+": rerun to resume when GitHub calls are available")
		}
		return 1
	}
	return 0
}
