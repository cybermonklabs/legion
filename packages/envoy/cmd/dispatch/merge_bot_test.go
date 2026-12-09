package main

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The boot's merge window evaluator (mergeWindowEvaluator) hands each evaluation of a pass that
// judges a repository to the boot's merge bot (newMergeBot): an evaluation of acme/widgets, which
// the modes name print, that frees a pull request every fact of R1 holds for records one group
// holding it at the bot's step, and the same evaluation of acme/gadgets, which they name off,
// records nothing. An evaluator whose hook is not the bot fails, and so does a bot that records in
// mode off.
func TestTheBootsEvaluatorHandsEachJudgedEvaluationToTheMergeBot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	repos := []string{"acme/widgets", "acme/gadgets"}
	bot := newMergeBot(bootConfig{MergeBotModes: mergebot.Modes{"acme/widgets": mergebot.ModePrint, "acme/gadgets": mergebot.ModeOff},
		MergeBotGroupSizes: mergebot.GroupSizes{"acme/widgets": 4}}, database.Pool, nil, api.Deps{Store: database})
	evaluator := mergeWindowEvaluator(bootConfig{MergeWindowWorkerURL: "http://merge-window.example:8780"}, database.Pool, nil, repos, bot, delivery.NewAttributor(refs.Renames{}))
	if evaluator.OnEvaluation == nil || evaluator.OnPass == nil || evaluator.WantsJudgement == nil {
		t.Fatal("the boot's evaluator does not forward evaluations, lease-held passes and mode policy")
	}
	if !evaluator.WantsJudgement("acme/widgets") || evaluator.WantsJudgement("acme/gadgets") || evaluator.WantsJudgement("acme/unconfigured") {
		t.Fatal("the boot requests bot judgements outside configured print mode")
	}
	head := strings.Repeat("1", 40)
	pr := mergewindow.PullRequest{Number: 7, Head: head, FactsHead: head, ChecksHead: head, HeadRef: "b7", BaseRef: "main",
		Approvals: []mergewindow.Approval{{Reviewer: "alice", Commit: head, Proof: mergewindow.Readiness{Ready: true}}}, SuccessfulChecks: []string{mergebot.CIOKCheck},
		Mergeable: mergewindow.MergeableYes, Rank: mergewindow.DeliveryRank{Known: true}}
	var passAt time.Time
	if err := database.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&passAt); err != nil {
		t.Fatal(err)
	}
	for _, repo := range repos {
		evaluator.OnEvaluation(t.Context(), repo, mergewindow.Snapshot{Repo: repo, DefaultBranch: "main", BaseSHA: strings.Repeat("b", 40),
			PullRequests: []mergewindow.PullRequest{pr}}, mergewindow.Evaluation{Judgement: storetest.Judgement(t, database.Pool, passAt), PassAt: passAt,
			Admissions: []mergewindow.Admission{{Number: 7, Head: head, Kind: mergewindow.Free}}})
	}

	bot.Step(t.Context())

	records := mergebotstore.New(database.Pool)
	group, held, err := records.LastGroup(t.Context(), "acme/widgets")
	if err != nil || !held || len(group.Members) != 1 || group.Members[0].Number != 7 || group.Mode != mergebot.ModePrint || group.Size != 4 {
		t.Fatalf("the bot recorded %+v (%t, %v) for acme/widgets; want one group in print mode holding #7 at N=4", group, held, err)
	}
	if group, held, err := records.LastGroup(t.Context(), "acme/gadgets"); err != nil || held {
		t.Fatalf("the bot recorded %+v (%t, %v) for acme/gadgets, which is off; want nothing", group, held, err)
	}
	if !slices.Equal(evaluator.Repos, repos) {
		t.Fatalf("the evaluator judges %v; want %v", evaluator.Repos, repos)
	}
}

func TestMergeBotLoopStartsOnlyForConfiguredEnabledRepos(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		repos  []string
		modes  mergebot.Modes
		starts int
	}{
		{"no configured repositories", nil, mergebot.Modes{"other/repo": mergebot.ModePrint}, 0},
		{"omitted modes default off", []string{"owner/repo"}, nil, 0},
		{"every mode is off", []string{"owner/a", "owner/b"}, mergebot.Modes{"owner/a": mergebot.ModeOff, "owner/b": mergebot.ModeOff}, 0},
		{"only an unconfigured repository is print", []string{"owner/repo"}, mergebot.Modes{"other/repo": mergebot.ModePrint}, 0},
		{"configured print repository", []string{"owner/repo"}, mergebot.Modes{"owner/repo": mergebot.ModePrint}, 1},
		{"configured stage repository", []string{"owner/repo"}, mergebot.Modes{"owner/repo": mergebot.ModeStage}, 1},
		{"configured land repository", []string{"owner/repo"}, mergebot.Modes{"owner/repo": mergebot.ModeLand}, 1},
		{"print after an off repository", []string{"owner/a", "owner/b"}, mergebot.Modes{"owner/a": mergebot.ModeOff, "owner/b": mergebot.ModePrint}, 1},
		{"two print repositories share one loop", []string{"owner/a", "owner/b"}, mergebot.Modes{"owner/a": mergebot.ModePrint, "owner/b": mergebot.ModePrint}, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			starts := 0
			startMergeBotLoop(&mergebot.Bot{Modes: row.modes}, row.repos, func() { starts++ })
			if starts != row.starts {
				t.Fatalf("loop launched %d times, want %d", starts, row.starts)
			}
		})
	}
}
