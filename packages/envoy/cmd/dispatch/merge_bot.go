package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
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
// repository's snapshot through the process's attributor, every open pull request that is not a
// draft for a repository whose bot mode is not off (LoadEveryWindowSnapshot), asks the conflict
// worker the boot names, posts the merge-window check run through gitHub at each repository's
// queue cap, and hands each evaluation of a pass that judges a repository to bot
// (Evaluator.OnEvaluation), which only keeps it.
func mergeWindowEvaluator(boot bootConfig, pool *store.Pool, gitHub *githubapp.Client, repos []string, bot *mergebot.Bot, attributor *delivery.Attributor, worker *conflicts.Client) *mergewindow.Evaluator {
	return &mergewindow.Evaluator{
		Pool:       pool,
		GitHub:     gitHub,
		Worker:     worker,
		Repos:      repos,
		ClaimRepos: mergeBotRepositories(boot.MergeBotModes, repos),
		QueueCaps:  boot.MergeWindowQueueCaps,
		Log:        slog.Default(),
		Load: func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
			load := attributor.LoadWindowSnapshot
			mode := boot.MergeBotModes.Of(repo)
			if mode != mergebot.ModeOff {
				load = attributor.LoadEveryWindowSnapshot
			}
			snapshot, err := load(ctx, pool, repo, now)
			if mode != mergebot.ModeOff {
				snapshot.Producer = mergewindow.AdmissionProducer{App: mergebot.MergeBotApp, Check: mergewindow.BotCheckRunName, Bot: true}
			} else if snapshot.Rules.MergeQueue {
				snapshot.Producer = mergewindow.AdmissionProducer{App: gitHub.AppID(), Check: mergewindow.CheckRunName}
			}
			return snapshot, err
		},
		OnEvaluation:         bot.OnEvaluation,
		OnPass:               bot.OnPass,
		OnReadinessConfirmed: bot.OnReadinessConfirmed,
		WantsJudgement:       bot.WantsJudgement,
	}
}

// newMergeBot supplies the boot's modes and retry policy, records, GitHub reads,
// gate results, staging worker, issue teller and land-mode writes. Its loop runs
// outside the merge window's evaluation passes. writer is what its writes go out with
// (openMergeBotWriter); a bot with a broker writes as the broker's App, so its reads take that
// App's push runs as the bot's.
func newMergeBot(boot bootConfig, pool *store.Pool, gitHub *githubapp.Client, deps api.Deps, worker *conflicts.Client, writer mergeBotWriter) *mergebot.Bot {
	gate := api.NewGateReader(deps, worker)
	records := mergebotstore.New(pool)
	reads := mergebotgithub.New(gitHub)
	if writer.grants != nil {
		reads = reads.WithWriterApp(brokertokens.WriterAppID, brokertokens.WriterAppSlug)
	}
	stagingReads := reads.ForStaging(slog.Default())
	bot := &mergebot.Bot{
		Modes:         boot.MergeBotModes,
		GroupSizes:    boot.MergeBotGroupSizes,
		Stacks:        boot.MergeBotStacks,
		Store:         mergeBotRecords{Store: records, pool: pool},
		GitHub:        &reads,
		Stagings:      records,
		StagingGitHub: &stagingReads,
		Results:       gate.ResultsAt,
		Log:           slog.Default(),
		Tokens:        mergeBotTokens{writer: writer},
		Teller:        api.NewMergeBotTeller(deps),
		Flaky:         mergebotgithub.FlakyRecordFor(boot.MergeBotRetryRecord, gitHub),
		Writes:        mergebotgithub.NewLandWrites(writer.gitHub, pool, writer),
	}
	if boot.MergeBotFast {
		bot.Intervals = mergebot.FastIntervals()
	}
	// A nil *conflicts.Client in the interface field would read as a configured worker, and the
	// staging step's nil check would let it through to a nil dereference.
	if worker != nil {
		bot.Builder = worker
	}
	return bot
}

// mergeBotRecords is the merge bot's store with the answered order asks it reads beside the
// journal: the asks package reads them and judges who answered (asks.OrderAnswers), since the bot
// may not import Dispatch's model.
type mergeBotRecords struct {
	*mergebotstore.Store
	pool *store.Pool
}

func (r mergeBotRecords) PersonOrderCandidates(ctx context.Context) ([]mergebot.PersonOrderCandidate, error) {
	answers, err := asks.OrderAnswers(ctx, r.pool, mergebot.PersonOrderQuestionPrefix)
	if err != nil {
		return nil, err
	}
	candidates := make([]mergebot.PersonOrderCandidate, len(answers))
	for i, a := range answers {
		candidates[i] = mergebot.PersonOrderCandidate(a)
	}
	return candidates, nil
}

// startMergeBotLoop launches the existing loop only for an enabled repository.
// Construction and evaluator hooks remain installed even when every repository is off.
func startMergeBotLoop(bot *mergebot.Bot, repos []string, start func()) {
	for _, repo := range repos {
		if bot.WantsJudgement(repo) {
			start()
			return
		}
	}
}

// mergeBotReadSince enables the process barrier when any served repository's bot is enabled.
// The same zero/nonzero result controls both snapshot interpretation and freshness reads.
func mergeBotReadSince(ctx context.Context, pool *store.Pool, repos []string, modes mergebot.Modes) (time.Time, error) {
	for _, repo := range repos {
		if modes.Of(repo) != mergebot.ModeOff {
			var since time.Time
			err := pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&since)
			return since, err
		}
	}
	return time.Time{}, nil
}
