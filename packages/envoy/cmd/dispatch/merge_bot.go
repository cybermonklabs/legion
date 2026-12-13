package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// mergeWindowEvaluator is the merge window's evaluator of repos the boot runs: it loads each
// repository's snapshot through the process's attributor, asks the conflict worker the boot
// names, posts the merge-window check run through gitHub at each repository's queue cap, and hands
// each evaluation of a pass that judges a repository to bot (Evaluator.OnEvaluation), which only
// keeps it.
func mergeWindowEvaluator(boot bootConfig, pool *store.Pool, gitHub *githubapp.Client, repos []string, bot *mergebot.Bot, attributor *delivery.Attributor, worker *conflicts.Client) *mergewindow.Evaluator {
	return &mergewindow.Evaluator{
		Pool:      pool,
		GitHub:    gitHub,
		Worker:    worker,
		Repos:     repos,
		QueueCaps: boot.MergeWindowQueueCaps,
		Log:       slog.Default(),
		Load: func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
			return attributor.LoadWindowSnapshot(ctx, pool, repo, now)
		},
		OnEvaluation:   bot.OnEvaluation,
		OnPass:         bot.OnPass,
		WantsJudgement: bot.WantsJudgement,
	}
}

// newMergeBot is the merge bot the boot sets as the merge window evaluator's hook
// (mergewindow.Evaluator.OnEvaluation): each repository in the mode modes gives it
// (DISPATCH_MERGE_BOT_MODES), its records on pool (mergebotstore), its reads of GitHub through the
// App's client (mergebotgithub), which hold no write, and its issue reader (api.GateReader on
// the API's Deps). As with startStoreLoops' API readers, its reads carry the system-work mark:
// the background loop has no request viewer. Its loop reads GitHub outside the window's passes.
func newMergeBot(modes mergebot.Modes, sizes mergebot.GroupSizes, pool *store.Pool, gitHub *githubapp.Client, deps api.Deps, worker *conflicts.Client) *mergebot.Bot {
	gate := api.NewGateReader(deps, worker)
	return &mergebot.Bot{
		Modes:      modes,
		GroupSizes: sizes,
		Store:      mergebotstore.New(pool),
		GitHub:     mergebotgithub.New(gitHub),
		Results: func(ctx context.Context, issue, head, repo, base string) (mergebot.IssueResults, error) {
			return gate.ResultsAt(store.WithSystemWork(ctx), issue, head, repo, base)
		},
		Log: slog.Default(),
	}
}

// startMergeBotLoop launches the existing loop only for a configured print-mode repository.
// Construction and evaluator hooks remain installed even when every repository is off.
func startMergeBotLoop(bot *mergebot.Bot, repos []string, start func()) {
	for _, repo := range repos {
		if bot.WantsJudgement(repo) {
			start()
			return
		}
	}
}

// mergeBotReadSince enables the process barrier only when a served repository is in print mode.
// The same zero/nonzero result controls both snapshot interpretation and freshness reads.
func mergeBotReadSince(ctx context.Context, pool *store.Pool, repos []string, modes mergebot.Modes) (time.Time, error) {
	for _, repo := range repos {
		if modes.Of(repo) == mergebot.ModePrint {
			var since time.Time
			err := pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&since)
			return since, err
		}
	}
	return time.Time{}, nil
}
