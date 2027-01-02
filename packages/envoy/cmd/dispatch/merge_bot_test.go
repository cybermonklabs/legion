package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestTheBootsEvaluatorHandsEachJudgedEvaluationToTheMergeBot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	repos := []string{"acme/widgets", "acme/gadgets"}
	bot := newMergeBot(bootConfig{MergeBotModes: mergebot.Modes{"acme/widgets": mergebot.ModePrint, "acme/gadgets": mergebot.ModeOff},
		MergeBotGroupSizes: mergebot.GroupSizes{"acme/widgets": 4}}, database.Pool, nil, core.Deps{Store: database}, nil, mergeBotWriter{}, nil)
	evaluator := mergeWindowEvaluator(bootConfig{}, database.Pool, nil, 0, repos, bot, delivery.NewAttributor(), nil, nil)
	if evaluator.OnEvaluation == nil || evaluator.OnPass == nil || evaluator.WantsJudgement == nil {
		t.Fatal("the boot's evaluator does not forward evaluations, lease-held passes and mode policy")
	}
	if !evaluator.WantsJudgement("acme/widgets") || evaluator.WantsJudgement("acme/gadgets") || evaluator.WantsJudgement("acme/unconfigured") {
		t.Fatal("the boot requests bot judgements outside configured print mode")
	}
	head := strings.Repeat("1", 40)
	base := strings.Repeat("b", 40)
	pr := mergewindow.PullRequest{Number: 7, Head: head, FactsHead: head, ChecksHead: head, HeadRef: "b7", BaseRef: "main",
		SuccessfulChecks: []string{mergebot.CIOKCheck, "pr-title"}, Rank: mergewindow.DeliveryRank{Known: true}}
	mergewindowtest.SetGitHubInputs(&pr, base)
	var passAt time.Time
	if err := database.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&passAt); err != nil {
		t.Fatal(err)
	}
	for _, repo := range repos {
		evaluator.OnEvaluation(t.Context(), repo, mergewindow.Snapshot{Repo: repo, DefaultBranch: "main", BaseSHA: base,
			GitHubReadinessCompleteAt: &passAt, PullRequests: []mergewindow.PullRequest{pr}}, mergewindow.Evaluation{Judgement: storetest.Judgement(t, database.Pool, passAt), PassAt: passAt,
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
}

func TestTheBootsMergeBotReadsItsPullRequestsOwnCIThroughTheApp(t *testing.T) {
	t.Parallel()
	_, pem := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.boot", PEM: pem}, "http://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	if newMergeBot(bootConfig{}, nil, client, core.Deps{}, nil, mergeBotWriter{}, nil).OwnCI == nil {
		t.Fatal("the boot's merge bot reads no fact on a pull request's own ci, though it has the App's client")
	}
}

func TestNativeWindowFindsItsAppWithoutANumericSetting(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	const appID = 4242
	pool := storetest.Open(t).Pool
	if _, err := pool.Exec(t.Context(), `insert into merge_window_repositories
		(repo,default_branch,base_sha,required_checks,merge_queue,read_at,github_readiness_complete_at)
		values($1,'main','base','{merge-window}',true,clock_timestamp(),clock_timestamp())`, repo); err != nil {
		t.Fatal(err)
	}
	var reads atomic.Int64
	url := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/app" {
			githubtest.Unexpected(t, w, r)
			return
		}
		reads.Add(1)
		_, _ = io.WriteString(w, `{"id":4242,"slug":"native-writer"}`)
	}})
	_, pem := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.native-writer", PEM: pem}, url)
	if err != nil {
		t.Fatal(err)
	}
	e := mergeWindowEvaluator(bootConfig{}, pool, client, 0, []string{repo}, &mergebot.Bot{}, delivery.NewAttributor(), nil, nil)
	p := mergewindow.PullRequest{Number: 7, Head: "head", BaseRef: "main"}
	mergewindowtest.SetGitHubInputs(&p, "base")
	p.GitHubReadiness.Rules.Required = []string{checknames.MergeWindowCheck}
	for range 2 {
		s, err := e.Load(t.Context(), repo, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range []int64{appID, appID + 1} {
			p.GitHubReadiness.Rules.Checks.CheckApps[checknames.MergeWindowCheck] = []int64{id}
			if got := mergewindow.GitHubAdmission(p, "base", s.Producer, s.Admission); got.Ready != (id == appID) {
				t.Fatalf("App %d, producer %+v: readiness %+v", id, s.Producer, got)
			}
		}
	}
	if got := reads.Load(); got != 1 {
		t.Fatalf("the client read its GitHub App %d times, want 1", got)
	}
}

func TestTheBootsSnapshotTakesDispatchVerificationOnlyFromTheSettingsApp(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	const dispatchApp = 4343
	pool := storetest.Open(t).Pool
	if _, err := pool.Exec(t.Context(), `insert into merge_window_repositories
		(repo,default_branch,base_sha,required_checks,merge_queue,read_at,github_readiness_complete_at)
		values($1,'main','base','{Dispatch verification}',false,clock_timestamp(),clock_timestamp())`, repo); err != nil {
		t.Fatal(err)
	}
	url := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) { githubtest.Unexpected(t, w, r) }})
	_, pem := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.dispatch", ID: dispatchApp, PEM: pem}, url)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{mergebot.ModeOff, mergebot.ModePrint, mergebot.ModeStage, mergebot.ModeLand} {
		t.Run(mode, func(t *testing.T) {
			boot := bootConfig{MergeBotModes: mergebot.Modes{repo: mode}}
			e := mergeWindowEvaluator(boot, pool, client, dispatchApp, []string{repo}, &mergebot.Bot{Modes: boot.MergeBotModes}, delivery.NewAttributor(), nil, nil)
			s, err := e.Load(t.Context(), repo, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			for _, app := range []int64{dispatchApp, dispatchApp + 1} {
				p := mergewindow.PullRequest{Number: 7, Head: "head", BaseRef: "main"}
				mergewindowtest.SetGitHubInputs(&p, "base")
				o := p.GitHubReadiness
				o.Rules.Required = append(o.Rules.Required, checknames.DispatchVerificationCheck)
				o.HeadChecks.Contexts = append(o.HeadChecks.Contexts, mergewindow.GitHubCheckEvidence{
					Name: checknames.DispatchVerificationCheck, App: app, Run: 2, State: "COMPLETED", Conclusion: "SUCCESS"})
				if got := mergewindow.GitHubAdmission(p, "base", s.Producer, s.Admission); got.Ready != (app == dispatchApp) {
					t.Fatalf("a Dispatch verification success of App %d beside DISPATCH_APP_ID=%d, producer %+v: readiness %+v", app, dispatchApp, s.Producer, got)
				}
			}
		})
	}
}

func TestTheBrokerBackedWindowLoadsItsSnapshotWithoutAnAppKey(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	const dispatchApp = 4343
	pool := storetest.Open(t).Pool
	if _, err := pool.Exec(t.Context(), `insert into merge_window_repositories
		(repo,default_branch,base_sha,required_checks,merge_queue,read_at,github_readiness_complete_at)
		values($1,'main','base','{}',false,clock_timestamp(),clock_timestamp())`, repo); err != nil {
		t.Fatal(err)
	}
	client, err := githubapp.NewRepositoryReader("http://127.0.0.1:1", func(context.Context, string, string) (string, int64, time.Time, error) {
		t.Error("loading the stored window facts asked the broker for a GitHub token")
		return "", 0, time.Time{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, setting := range []struct {
		name string
		app  int64
	}{{"no DISPATCH_APP_ID", 0}, {"DISPATCH_APP_ID", dispatchApp}} {
		for _, mode := range []string{mergebot.ModeOff, mergebot.ModePrint} {
			t.Run(mode+" "+setting.name, func(t *testing.T) {
				boot := bootConfig{MergeBotModes: mergebot.Modes{repo: mode}}
				e := mergeWindowEvaluator(boot, pool, client, setting.app, []string{repo}, nil, delivery.NewAttributor(), nil, nil)
				e.ReadOnly = true
				s, err := e.Load(t.Context(), repo, time.Now())
				if err != nil || s.BaseSHA != "base" || s.Unread != "" {
					t.Fatalf("the keyless reader's snapshot of %s in %s mode: base=%q unread=%q error=%v", repo, mode, s.BaseSHA, s.Unread, err)
				}
				for _, app := range []int64{dispatchApp, dispatchApp + 1} {
					p := mergewindow.PullRequest{Number: 7, Head: "head", BaseRef: "main"}
					mergewindowtest.SetGitHubInputs(&p, "base")
					o := p.GitHubReadiness
					o.Rules.Required = append(o.Rules.Required, checknames.DispatchVerificationCheck)
					o.HeadChecks.Contexts = append(o.HeadChecks.Contexts, mergewindow.GitHubCheckEvidence{
						Name: checknames.DispatchVerificationCheck, App: app, Run: 2, State: "COMPLETED", Conclusion: "SUCCESS"})
					want := app == setting.app
					if got := mergewindow.GitHubAdmission(p, "base", s.Producer, s.Admission); got.Ready != want || (!want && got.Failed != checknames.DispatchVerificationCheck) {
						t.Fatalf("a Dispatch verification success of App %d beside DISPATCH_APP_ID=%d, producer %+v: readiness %+v", app, setting.app, s.Producer, got)
					}
				}
			})
		}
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
			runner := jobRunner{roles: roles.All}
			stopped, stop := context.WithCancel(t.Context())
			stop()
			loop, err := startMergeBotLoop(stopped, &runner, &mergebot.Bot{Modes: row.modes, StagingLeases: unusedLeases{}}, row.repos)
			if err != nil {
				t.Fatalf("start the merge bot: %v", err)
			}
			waitForJob(loop)
			if starts := len(runner.started); starts != row.starts {
				t.Fatalf("loop launched %d times, want %d", starts, row.starts)
			}
		})
	}
}

// unusedLeases is StagingLeases that no staging step asks: a bot whose loop starts with no
// judgement of the window steps no staging.
type unusedLeases struct{}

func (unusedLeases) Acquire(context.Context) (*pgxpool.Conn, error) {
	return nil, errors.New("the test's bot takes no staging lease")
}

// Dispatch's start refuses a merge bot that has a repository in land mode and no StagingLeases, and
// starts no loop: without the staging lease, a staging step that outlasts its claim can run beside
// another process's step of the same repository, and in land each step can merge. The boot hands the
// bot the lease pool it reserved for the merge bot (mergeBotStagingLeases), and a process that
// reserved none holds a nil pool, which the start refuses too. The control starts the same bot with
// StagingLeases, and its loop runs steps until the start's context ends. A repository in stage mode
// starts without the lease, as a process from before the lease does.
func TestTheStartRefusesAMergeBotInLandModeWithoutItsStagingLease(t *testing.T) {
	t.Parallel()
	const land, stage = "owner/land", "owner/stage"
	for _, row := range []struct {
		name    string
		modes   mergebot.Modes
		leases  duty.Leases
		refused bool
	}{
		{"land without StagingLeases", mergebot.Modes{land: mergebot.ModeLand}, nil, true},
		{"land without a reserved lease pool", mergebot.Modes{land: mergebot.ModeLand}, mergeBotStagingLeases(nil), true},
		{"land beside stage without StagingLeases", mergebot.Modes{land: mergebot.ModeLand, stage: mergebot.ModeStage}, nil, true},
		{"land with StagingLeases", mergebot.Modes{land: mergebot.ModeLand}, unusedLeases{}, false},
		{"land with a reserved lease pool", mergebot.Modes{land: mergebot.ModeLand}, mergeBotStagingLeases(new(store.LeasePool)), false},
		{"land beside stage with StagingLeases", mergebot.Modes{land: mergebot.ModeLand, stage: mergebot.ModeStage}, unusedLeases{}, false},
		{"stage without StagingLeases", mergebot.Modes{stage: mergebot.ModeStage}, nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			runner := jobRunner{roles: roles.All}
			stepped := make(chan struct{}, 1)
			bot := &mergebot.Bot{Modes: row.modes, StagingLeases: row.leases, Log: slog.New(slog.DiscardHandler),
				Intervals: mergebot.Intervals{Step: time.Millisecond},
				// Step reads the bot's time once per step, and nothing else of this bot reads it.
				Now: func() time.Time {
					select {
					case stepped <- struct{}{}:
					default:
					}
					return time.Now()
				}}
			loop, err := startMergeBotLoop(ctx, &runner, bot, []string{land, stage})
			if row.refused {
				if !errors.Is(err, mergebot.ErrLandWithoutStagingLeases) || !strings.Contains(err.Error(), land) || strings.Contains(err.Error(), stage) {
					t.Fatalf("the start answered %v, want mergebot.ErrLandWithoutStagingLeases naming %s alone", err, land)
				}
				if loop != nil || len(runner.started) != 0 {
					t.Fatalf("the refused start launched %v", runner.started)
				}
				return
			}
			if err != nil {
				t.Fatalf("the start answered %v, want the bot to run", err)
			}
			if want := []string{jobs[jobMergeBot].name}; !slices.Equal(runner.started, want) || loop == nil {
				t.Fatalf("the start launched %v, want %v", runner.started, want)
			}
			testwait.Receive(t, "a step of the merge bot's loop", (<-chan struct{})(stepped))
			select {
			case <-loop:
				t.Fatal("the merge bot's loop ended while the start's context lived")
			default:
			}
			stop()
			testwait.Receive(t, "the merge bot's loop to end with the start's context", loop)
		})
	}
}

// bootRules is GitHub's answer to the evaluator's read of the rules of the default branch now: one
// required check, merge-window, with a merge_queue rule where mergeQueue is set.
type bootRules struct {
	mu         sync.Mutex
	mergeQueue bool
	reads      int
}

func (r *bootRules) ReadBranchRules(_ context.Context, _, branch string) (mergewindow.GitHubReadinessRules, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reads++
	return mergewindow.GitHubReadinessRules{Ref: branch, Required: []string{checknames.MergeWindowCheck},
		Checks: mergewindow.BranchRules{Read: true, MergeQueue: r.mergeQueue, Version: strconv.FormatBool(r.mergeQueue)}}, nil
}

func (r *bootRules) set(mergeQueue bool) (reads int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.mergeQueue = mergeQueue
	return r.reads
}

// The boot's merge bot reads the rules of the default branch through the reader newMergeBot is
// handed, the one the window judges with; a bot handed none holds no reader, and so takes the rules
// as never current (mergebot's TestAMergeBotWithNoRulesReaderStartsAndLandsNothing).
//
// Fails where newMergeBot leaves the bot's reader unset, so the bot reads the rules only where a
// caller remembers to set the reader after it.
func TestTheBootsMergeBotReadsTheRulesThroughTheReaderItIsHanded(t *testing.T) {
	t.Parallel()
	rules := &bootRules{}
	if bot := newMergeBot(bootConfig{}, nil, nil, core.Deps{}, nil, mergeBotWriter{}, rules); bot.Rules != mergewindow.BranchRulesReader(rules) {
		t.Fatalf("the boot's merge bot reads the rules through %v, want the reader it was handed", bot.Rules)
	}
	if bot := newMergeBot(bootConfig{}, nil, nil, core.Deps{}, nil, mergeBotWriter{}, nil); bot.Rules != nil {
		t.Fatalf("a merge bot handed no reader reads the rules through %v", bot.Rules)
	}
}

// The boot's evaluator chooses a repository's producer by the rules GitHub applies to its default
// branch at the decision, read once in Load: a merge_queue rule makes the window the producer of
// merge-window, and its removal, with the recorded row still saying a queue applies, makes it none.
//
// Fails where Load chooses the producer by the recorded rules, or reads the rules more than once.
func TestTheBootsProducerFollowsTheRulesGitHubAppliesNow(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	const dispatchApp = 4444
	pool := storetest.Open(t).Pool
	if _, err := pool.Exec(t.Context(), `insert into merge_window_repositories
		(repo,default_branch,base_sha,required_checks,merge_queue,read_at,github_readiness_complete_at)
		values($1,'main','base','{merge-window}',true,clock_timestamp(),clock_timestamp())`, repo); err != nil {
		t.Fatal(err)
	}
	url := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) { githubtest.Unexpected(t, w, r) }})
	_, pem := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.dispatch", ID: dispatchApp, PEM: pem}, url)
	if err != nil {
		t.Fatal(err)
	}
	rules := &bootRules{}
	e := mergeWindowEvaluator(bootConfig{}, pool, client, dispatchApp, []string{repo}, &mergebot.Bot{}, delivery.NewAttributor(), nil, rules)
	for i, row := range []struct {
		mergeQueue bool
		check      string
	}{{false, ""}, {true, checknames.MergeWindowCheck}, {false, ""}} {
		before := rules.set(row.mergeQueue)
		s, err := e.Load(t.Context(), repo, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if reads := rules.set(row.mergeQueue) - before; reads != 1 || s.Rules.MergeQueue != row.mergeQueue || s.Producer.Check != row.check || s.Producer.DispatchApp != dispatchApp {
			t.Fatalf("Load %d under a merge_queue rule %t: %d reads, rules %+v, producer %+v; want one read and the producer of %q",
				i+1, row.mergeQueue, reads, s.Rules, s.Producer, row.check)
		}
	}
}
