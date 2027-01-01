package main

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/checknames"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// mergeWindowEvaluator builds the merge window's evaluator. Where rules is not nil, each decision
// reads the rules GitHub applies to the default branch from it once (mergewindow.Evaluator
// ReadBranchRules), before Load chooses the producer: the window judges under the rules of that read.
func mergeWindowEvaluator(boot bootConfig, pool *store.Pool, gitHub *githubapp.Client, dispatchAppID int64, repos []string, bot *mergebot.Bot, attributor *delivery.Attributor, worker *conflicts.Client, rules mergewindow.BranchRulesReader) *mergewindow.Evaluator {
	var nativeWriterApp atomic.Int64
	dispatchApp := func(ctx context.Context) (int64, error) {
		if dispatchAppID != 0 {
			return dispatchAppID, nil
		}
		if id := nativeWriterApp.Load(); id != 0 {
			return id, nil
		}
		id, _, err := gitHub.AppIdentity(ctx)
		if errors.Is(err, githubapp.ErrNoAppKey) {
			return 0, nil
		}
		if err != nil {
			return 0, err
		}
		nativeWriterApp.Store(id)
		return id, nil
	}
	var evaluator *mergewindow.Evaluator
	evaluator = &mergewindow.Evaluator{
		Pool:                pool,
		GitHub:              gitHub,
		Worker:              worker,
		Repos:               repos,
		ClaimRepos:          mergeBotRepositories(boot.MergeBotModes, repos),
		QueueCaps:           boot.MergeWindowQueueCaps,
		Log:                 slog.Default(),
		CIGate:              boot.MergeWindowCIGate,
		RunningHolderLimits: boot.MergeWindowRunningHolderLimits,
		Rules:               rules,
		Load: func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
			load := attributor.LoadWindowSnapshot
			mode := boot.MergeBotModes.Of(repo)
			if mode != mergebot.ModeOff {
				load = attributor.LoadEveryWindowSnapshot
			}
			snapshot, err := load(ctx, pool, repo, now)
			if err != nil {
				return snapshot, err
			}
			// The producer of a repository with a merge queue follows the rules GitHub applies now.
			snapshot = evaluator.ReadBranchRules(ctx, repo, snapshot)
			app, err := dispatchApp(ctx)
			if err != nil {
				return snapshot, err
			}
			if mode != mergebot.ModeOff {
				snapshot.Producer = mergebot.CheckProducer()
				snapshot.Admission, snapshot.BotRoute = mergewindow.RequireHeadCIOK, true
				snapshot.BotHeadChecks = boot.MergeBotModes.HeadChecksEnabled(repo)
			} else if snapshot.Rules.MergeQueue {
				snapshot.Producer = mergewindow.AdmissionProducer{App: app, Check: checknames.MergeWindowCheck}
			}
			snapshot.Producer.DispatchApp = app
			return snapshot, nil
		},
	}
	if bot != nil {
		evaluator.OnEvaluation = bot.OnEvaluation
		evaluator.OnPass = bot.OnPass
		evaluator.WantsJudgement = bot.WantsJudgement
	}
	return evaluator
}

// newMergeBot builds the merge bot. rules reads the rules GitHub applies to a repository's default
// branch now, the reader the window judges with: the bot compares them with the rules of the
// judgment it acts on before it starts a staging and at each guard of a landing. A bot built with
// no reader takes those rules as never current, so it starts and lands nothing.
func newMergeBot(boot bootConfig, pool *store.Pool, gitHub *githubapp.Client, deps core.Deps, worker *conflicts.Client, writer mergeBotWriter, rules mergewindow.BranchRulesReader) *mergebot.Bot {
	gate := apidelivery.NewGateReader(deps, worker)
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
	teller := apidelivery.NewMergeBotTeller(deps)
	records = records.WithMainFailureWriter(teller.MainFailureWriter(boot.MergeBotMainFailureDocument, reads.LastPackageCommit))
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
		GroupTargets:  records.GroupTargetReports,
		Log:           slog.Default(),
		Tokens:        mergeBotTokens{writer: writer, profiles: boot.MergeBotProfiles},
		Teller:        teller,
		Writes:        mergebotgithub.NewLandWrites(writer.gitHub, pool, writer).WithProfiles(boot.MergeBotProfiles),
		Rules:         rules,
	}
	if worker != nil {
		bot.Builder = worker
	}
	withBuildTester(bot, boot, records)
	if gitHub != nil {
		bot.OwnCI = reads.OwnCI
	}
	return bot
}

// mergeBotStagingLeases is pool as the merge bot's StagingLeases, or none where pool is nil: a nil
// *store.LeasePool held in duty.Leases is not nil, so the start's check
// (mergebot.Bot.CheckStagingLeases) would take it for a lease.
func mergeBotStagingLeases(pool *store.LeasePool) duty.Leases {
	if pool == nil {
		return nil
	}
	return pool
}

// startMergeBotLoop starts the merge bot's loop where a repository of repos has a mode other than
// off. It refuses, and starts nothing, where a repository of repos is in land mode and the bot has
// no StagingLeases (mergebot.Bot.CheckStagingLeases).
func startMergeBotLoop(ctx context.Context, runner *jobRunner, bot *mergebot.Bot, repos []string) (<-chan struct{}, error) {
	if err := bot.CheckStagingLeases(repos); err != nil {
		return nil, err
	}
	for _, repo := range repos {
		if bot.WantsJudgement(repo) {
			return runner.startTrackedJob(jobMergeBot, func() {
				if bot.BuildTester != nil {
					go bot.BuildTester.Watch(ctx, bot.Wake)
				}
				go bot.RunMainFailureRecords(ctx)
				<-ctx.Done()
			}), nil
		}
	}
	return nil, nil
}
