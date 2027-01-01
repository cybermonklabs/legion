package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	apiMoveDelivery "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/brokertokens"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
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
			if boot.MergeBotModes.Of(repo) != mergebot.ModeOff {
				load = attributor.LoadEveryWindowSnapshot
			}
			snapshot, err := load(ctx, pool, repo, now)
			snapshot.BotHeadChecks = boot.MergeBotModes.HeadChecksEnabled(repo)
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
	reads := mergebotgithub.New(gitHub)
	if writer.grants != nil {
		reads = reads.WithWriterApp(brokertokens.WriterAppID, brokertokens.WriterAppSlug)
	}
	if pool != nil {
		reads = reads.WithStoredRuns(func(ctx context.Context, repo, sha, event string) (cievents.StoredRuns, error) {
			return cievents.WorkflowRunsAt(ctx, pool, repo, sha, mergebotgithub.CIWorkflow, event)
		})
	}
	stagingReads := reads.ForStaging(slog.Default())
	bot := &mergebot.Bot{
		Modes:         boot.MergeBotModes,
		GroupSizes:    boot.MergeBotGroupSizes,
		Intervals:     boot.mergeBotIntervals(),
		Stacks:        boot.MergeBotStacks,
		Store:         records,
		GitHub:        &reads,
		Stagings:      records,
		StagingGitHub: &stagingReads,
		Results:       gate.ResultsAt,
		Log:           slog.Default(),
		Tokens:        mergeBotTokens{writer: writer, profiles: boot.MergeBotProfiles},
		Teller:        apiMoveDelivery.NewMergeBotTeller(deps),
		Writes:        mergebotgithub.NewLandWrites(writer.gitHub, pool, writer).WithProfiles(boot.MergeBotProfiles),
	}
	if worker != nil {
		bot.Builder = worker
	}
	if gitHub != nil {
		bot.OwnCI = reads.OwnCI
	}
	return bot
}

func startMergeBotLoop(ctx context.Context, runner *jobRunner, bot *mergebot.Bot, repos []string) <-chan struct{} {
	for _, repo := range repos {
		if bot.WantsJudgement(repo) {
			return runner.startTrackedJob(jobMergeBot, func() { bot.Run(ctx) })
		}
	}
	return nil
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
