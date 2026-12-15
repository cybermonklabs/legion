package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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
			snapshot, err := attributor.LoadWindowSnapshot(ctx, pool, repo, now)
			snapshot.BotHeadChecks = boot.MergeBotModes.HeadChecksEnabled(repo)
			return snapshot, err
		},
		OnEvaluation:   bot.OnEvaluation,
		OnPass:         bot.OnPass,
		WantsJudgement: bot.WantsJudgement,
	}
}

// mergeWindowWiring is the merge bot and the merge window's evaluator as main runs them
// (wireMergeWindow), with the ID of the App the bot writes as, for the merge window's boot line.
type mergeWindowWiring struct {
	bot       *mergebot.Bot
	evaluator *mergewindow.Evaluator
	botAppID  int64
}

// wireMergeWindow builds the merge bot's writer (mergeBotWriter) on limits and counted, the merge
// bot, which writes through it and reads through gitHub, Dispatch's own App client, and the merge
// window's evaluator of repos, which posts through gitHub and hands each evaluation to the bot.
// botAppID is the bot App's ID, or appID, the DISPATCH_APP_* App's, where no
// DISPATCH_MERGE_BOT_APP_* setting is set. main and the merge bot's App tests both build the
// bot and the evaluator here, so the tests see the clients main hands each of them.
func (boot *bootConfig) wireMergeWindow(pool *store.Pool, gitHub *githubapp.Client, appID int64, limits githubapp.Limits, counted *githubrate.Counter,
	deps api.Deps, worker *conflicts.Client, repos []string, attributor *delivery.Attributor) (mergeWindowWiring, error) {
	writer, err := boot.mergeBotWriter(gitHub, limits, counted)
	if err != nil {
		return mergeWindowWiring{}, err
	}
	bot := newMergeBot(*boot, pool, gitHub, writer, deps, worker)
	wired := mergeWindowWiring{bot: bot, evaluator: mergeWindowEvaluator(*boot, pool, gitHub, repos, bot, attributor, worker), botAppID: appID}
	if boot.MergeBotApp != nil {
		wired.botAppID = boot.MergeBotApp.ID
	}
	return wired, nil
}

// newMergeBot supplies the boot's modes and retry policy, records, GitHub reads,
// gate results, staging worker, issue teller and land-mode writes. Its loop runs
// outside the merge window's evaluation passes. Every GitHub write it makes goes through writer
// (mergeBotWriter), and every read through gitHub, Dispatch's own App client, which takes the
// bot's own check runs and queue events to be writer's App's.
func newMergeBot(boot bootConfig, pool *store.Pool, gitHub, writer *githubapp.Client, deps api.Deps, worker *conflicts.Client) *mergebot.Bot {
	gate := api.NewGateReader(deps, worker)
	records := mergebotstore.New(pool)
	reads := mergebotgithub.New(gitHub).WrittenBy(writer)
	stagingReads := reads.ForStaging(slog.Default())
	bot := &mergebot.Bot{
		Modes:           boot.MergeBotModes,
		GroupSizes:      boot.MergeBotGroupSizes,
		GateAbsentAllow: boot.MergeBotGateAbsentAllow,
		Store:           mergeBotRecords{Store: records, pool: pool},
		GitHub:          &reads,
		Stagings:        records,
		StagingGitHub:   &stagingReads,
		TreeChecks:      records,
		TreeGitHub:      &reads,
		Results:         gate.ResultsAt,
		Log:             slog.Default(),
		Tokens:          mergeBotTokens{writer: writer, reader: gitHub},
		Teller:          api.NewMergeBotTeller(deps),
		Flaky:           mergebotgithub.FlakyRecordFor(boot.MergeBotRetryRecord, gitHub),
		Writes:          mergebotgithub.NewLandWrites(gitHub, writer, pool),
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

// mergeBotWriter is the client every GitHub write of the merge bot goes through: gitHub,
// Dispatch's own App client, where no DISPATCH_MERGE_BOT_APP_* setting is set, and otherwise a
// client of boot.MergeBotApp (githubapp.NewRepositoryWriter) on limits, the GitHub rate limits
// every process shares, and counted, the process's one count of its calls to GitHub. Building it
// sends nothing.
func (boot *bootConfig) mergeBotWriter(gitHub *githubapp.Client, limits githubapp.Limits, counted *githubrate.Counter) (*githubapp.Client, error) {
	if boot.MergeBotApp == nil {
		return gitHub, nil
	}
	return githubapp.NewRepositoryWriter(boot.MergeBotApp, boot.GitHubAPIBase, githubapp.WithLimits(limits), githubapp.WithRateCounter(counted))
}

// mergeBotTokens mints the staging's tokens: through writer, the merge bot's writer, the
// contents-write token the conflict worker pushes and deletes the staging refs with, and fetches
// with beside the push, and its twin with Workflows write for a push of a workflow change;
// through reader, Dispatch's own App client, the contents-read token of a fetch that writes
// nothing (the person-order coverage check). StagingGranted reads the writer installation's grant
// and mints nothing.
type mergeBotTokens struct {
	writer, reader *githubapp.Client
}

func (t mergeBotTokens) ContentsWriteToken(ctx context.Context, repo string) (string, error) {
	return repositoryToken(ctx, repo, t.writer.RepositoryContentsWriteToken)
}

func (t mergeBotTokens) WorkflowsWriteToken(ctx context.Context, repo string) (string, error) {
	return repositoryToken(ctx, repo, t.writer.RepositoryWorkflowsWriteToken)
}

func (t mergeBotTokens) FetchToken(ctx context.Context, repo string) (string, error) {
	return repositoryToken(ctx, repo, t.reader.RepositoryContentsToken)
}

func (t mergeBotTokens) StagingGranted(ctx context.Context, repo string, writes ...string) error {
	owner, name, err := refs.SplitGitHubRepo(repo)
	if err != nil {
		return err
	}
	return t.writer.RepositoryWritesGranted(githubrate.WithCaller(ctx, mergebot.GitHubCaller), owner, name, writes...)
}

// repositoryToken is the token mint gives repo, an "owner/name", under the merge bot's caller kind.
func repositoryToken(ctx context.Context, repo string, mint func(context.Context, string, string) (string, time.Time, error)) (string, error) {
	owner, name, err := refs.SplitGitHubRepo(repo)
	if err != nil {
		return "", err
	}
	token, _, err := mint(githubrate.WithCaller(ctx, mergebot.GitHubCaller), owner, name)
	return token, err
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
		candidates[i] = mergebot.PersonOrderCandidate{
			AskID: a.AskID, IssueKey: a.IssueKey, Question: a.Question, Options: a.Options,
			Answered: a.Answered, Selected: a.Selected, Text: a.Text, AnsweredAt: a.AnsweredAt,
			AnswerEventID: a.AnswerEventID, ProvenPerson: a.ProvenPerson, ApproveScope: a.ApproveScope,
			ReadError: a.ReadError,
		}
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
