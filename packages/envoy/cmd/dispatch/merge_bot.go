package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveDelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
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

func mergeWindowEvaluator(boot bootConfig, pool *store.Pool, gitHub *githubapp.Client, repos []string, bot *mergebot.Bot, attributor *delivery.Attributor, worker *conflicts.Client) *mergewindow.Evaluator {
	evaluator := &mergewindow.Evaluator{
		Pool:                pool,
		GitHub:              gitHub,
		Worker:              worker,
		Repos:               repos,
		ClaimRepos:          mergeBotRepositories(boot.MergeBotModes, repos),
		QueueCaps:           boot.MergeWindowQueueCaps,
		Log:                 slog.Default(),
		CIGate:              boot.MergeWindowCIGate,
		RunningHolderLimits: boot.MergeWindowRunningHolderLimits,
		Load: func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
			load := attributor.LoadWindowSnapshot
			botEnabled := boot.MergeBotModes.Of(repo) != mergebot.ModeOff
			if botEnabled {
				load = attributor.LoadEveryWindowSnapshot
			}
			snapshot, err := load(ctx, pool, repo, now)
			snapshot.BotHeadChecks = boot.MergeBotModes.HeadChecksEnabled(repo)
			if botEnabled {
				snapshot.HeadCheckPriority = mergewindow.HeadCheckPriority{
					VerdictJob: boot.MergeBotStaging.VerdictJob,
					OwnCIJob:   boot.MergeBotOwnCI.Job,
				}
			}
			return snapshot, err
		},
	}
	if bot != nil {
		evaluator.OnEvaluation = bot.OnEvaluation
		evaluator.OnPass = bot.OnPass
		evaluator.WantsJudgement = bot.WantsJudgement
	}
	return evaluator
}

func newMergeBot(boot bootConfig, pool *store.Pool, gitHub *githubapp.Client, deps core.Deps, worker *conflicts.Client, writer mergeBotWriter) *mergebot.Bot {
	gate := apiMoveDelivery.NewGateReader(deps, worker)
	records := mergebotstore.New(pool).WithEvents(deps.Events)
	reads := mergebotgithub.New(gitHub).WithStagingConfig(boot.MergeBotStaging).WithOwnCIConfig(boot.MergeBotOwnCI)
	if writer.grants != nil {
		reads = reads.WithWriterApp(brokertokens.WriterAppID, brokertokens.WriterAppSlug)
	}
	stagingReads := reads.ForStaging(slog.Default())
	bot := &mergebot.Bot{
		Modes:         boot.MergeBotModes,
		GroupSizes:    boot.MergeBotGroupSizes,
		Stacks:        boot.MergeBotStacks,
		Store:         records,
		GitHub:        &reads,
		Stagings:      records,
		StagingGitHub: &stagingReads,
		StagingConfig: boot.MergeBotStaging,
		Results:       gate.ResultsAt,
		Log:           slog.Default(),
		Tokens:        mergeBotTokens{writer: writer},
		Teller:        apiMoveDelivery.NewMergeBotTeller(deps),
		Writes:        mergebotgithub.NewLandWrites(writer.gitHub, pool, writer),
	}
	if boot.MergeBotFast {
		bot.Intervals = mergebot.FastIntervals()
	}
	if worker != nil {
		bot.Builder = worker
	}
	if gitHub != nil {
		bot.OwnCI = reads.OwnCI
	}
	return bot
}

func startMergeBotLoop(bot *mergebot.Bot, repos []string, start func()) {
	for _, repo := range repos {
		if bot.WantsJudgement(repo) {
			start()
			return
		}
	}
}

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
