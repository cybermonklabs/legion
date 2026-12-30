package main

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestTheBootsEvaluatorHandsEachJudgedEvaluationToTheMergeBot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	repos := []string{"acme/widgets", "acme/gadgets"}
	bot := newMergeBot(bootConfig{MergeBotModes: mergebot.Modes{"acme/widgets": mergebot.ModePrint, "acme/gadgets": mergebot.ModeOff},
		MergeBotGroupSizes: mergebot.GroupSizes{"acme/widgets": 4}}, database.Pool, nil, core.Deps{Store: database}, nil, mergeBotWriter{})
	evaluator := mergeWindowEvaluator(bootConfig{}, database.Pool, nil, repos, bot, delivery.NewAttributor(), nil)
	if evaluator.OnEvaluation == nil || evaluator.OnPass == nil || evaluator.WantsJudgement == nil {
		t.Fatal("the boot's evaluator does not forward evaluations, lease-held passes and mode policy")
	}
	if !evaluator.WantsJudgement("acme/widgets") || evaluator.WantsJudgement("acme/gadgets") || evaluator.WantsJudgement("acme/unconfigured") {
		t.Fatal("the boot requests bot judgements outside configured print mode")
	}
	head := strings.Repeat("1", 40)
	pr := mergewindow.PullRequest{Number: 7, Head: head, FactsHead: head, ChecksHead: head, HeadRef: "b7", BaseRef: "main",
		Approvals: []mergewindow.Approval{{Reviewer: "alice", Commit: head}}, SuccessfulChecks: []string{mergebot.CIOKCheck, "pr-title", "private-names"},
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
}

func TestTheBootsMergeBotReadsItsPullRequestsOwnCIThroughTheApp(t *testing.T) {
	t.Parallel()
	_, pem := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.boot", PEM: pem}, "http://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	if newMergeBot(bootConfig{}, nil, client, core.Deps{}, nil, mergeBotWriter{}).OwnCI == nil {
		t.Fatal("the boot's merge bot reads no fact on a pull request's own ci, though it has the App's client")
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
			waitForJob(startMergeBotLoop(stopped, &runner, &mergebot.Bot{Modes: row.modes}, row.repos))
			if starts := len(runner.started); starts != row.starts {
				t.Fatalf("loop launched %d times, want %d", starts, row.starts)
			}
		})
	}
}

type mergeableBootTransport struct {
	graphQL atomic.Int32
	base    *http.Transport
}

func newMergeableBootTransport(t *testing.T) *mergeableBootTransport {
	t.Helper()
	base := http.DefaultTransport.(*http.Transport).Clone()
	t.Cleanup(base.CloseIdleConnections)
	return &mergeableBootTransport{base: base}
}

func (r *mergeableBootTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if githubtest.Path(req.URL.Path) == "/graphql" {
		r.graphQL.Add(1)
	}
	return r.base.RoundTrip(req)
}

func TestMergeBotBootBarrierIsScopedToEnabledModes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		modes   mergebot.Modes
		barrier bool
	}{
		{"default off", nil, false},
		{"every repository off", mergebot.Modes{mergewindowtest.Repo: mergebot.ModeOff, "o/other": mergebot.ModeOff}, false},
		{"one repository print", mergebot.Modes{mergewindowtest.Repo: mergebot.ModePrint, "o/other": mergebot.ModeOff}, true},
		{"one repository stage", mergebot.Modes{mergewindowtest.Repo: mergebot.ModeStage, "o/other": mergebot.ModeOff}, true},
		{"one repository land", mergebot.Modes{mergewindowtest.Repo: mergebot.ModeLand, "o/other": mergebot.ModeOff}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			h := mergewindowtest.NewHarness(t, database)
			head := h.Commit(h.Origin.SHA("main"), "approved head", map[string]string{"p.txt": "p\n"})
			h.Issue("ACME-1", "ACME", 2, "M")
			h.Open(1, "ACME-1", head, "b1", "main")
			h.GitHub.Edit(1, func(p *mergewindowtest.Pull) { p.Mergeable = "MERGEABLE" })
			h.Approve(1, head)
			h.Settle(1, head)
			h.Reconcile()
			repos := []string{mergewindowtest.Repo, "o/other"}
			since, err := mergeBotReadSince(t.Context(), database.Pool, repos, row.modes)
			if err != nil {
				t.Fatal(err)
			}
			attributor := delivery.NewAttributor().WithMergeWindow(repos).WithMergeableReadSince(since)
			before, err := attributor.LoadWindowSnapshot(t.Context(), database.Pool, mergewindowtest.Repo, h.Clock.Now())
			if err != nil || len(before.PullRequests) != 1 {
				t.Fatalf("before refresh: snapshot=%+v error=%v", before, err)
			}
			transport := newMergeableBootTransport(t)
			client := h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: transport}))
			reconcile := delivery.NewWindowReconcile(database.Pool, client, h.CI, repos, nil).WithMergeableReadSince(since, processes.LiveWindow)
			if err := reconcile.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
			after, err := attributor.LoadWindowSnapshot(t.Context(), database.Pool, mergewindowtest.Repo, h.Clock.Now())
			if err != nil || len(after.PullRequests) != 1 {
				t.Fatalf("after refresh: snapshot=%+v error=%v", after, err)
			}
			reads := transport.graphQL.Load()
			wantBefore, wantReads := mergewindow.MergeableYes, int32(0)
			if row.barrier {
				wantBefore, wantReads = mergewindow.MergeableUnknown, 1
			}
			if before.PullRequests[0].Mergeable != wantBefore || after.PullRequests[0].Mergeable != mergewindow.MergeableYes ||
				reads != wantReads || since.IsZero() == row.barrier {
				t.Fatalf("barrier=%t: before=%q after=%q mergeability queries=%d barrier=%v; want before=%q after=MERGEABLE queries=%d",
					row.barrier, before.PullRequests[0].Mergeable, after.PullRequests[0].Mergeable, reads, since, wantBefore, wantReads)
			}
		})
	}
}

type heldTeller struct {
	pool             *store.Pool
	entered, release chan struct{}
	enter            sync.Once
	wrote            chan error
}

func (h *heldTeller) Tell(ctx context.Context, left mergebot.StagingLeft) (bool, error) {
	h.enter.Do(func() { close(h.entered) })
	<-h.release
	_, err := h.pool.Exec(context.WithoutCancel(ctx), `insert into held_tell_writes (staging, number) values ($1, $2)`, left.Staging.String(), left.Number)
	select {
	case h.wrote <- err:
	default:
	}
	return err == nil, err
}

func seedUntoldDeparture(t *testing.T, database *store.Store) mergebot.StagingLeft {
	t.Helper()
	ctx := t.Context()
	var now time.Time
	if err := database.Pool.QueryRow(ctx, `select now()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	group := mergebot.Group{Repo: "acme/widgets", ID: uuid.Must(uuid.NewV7()), BaseSHA: "base", Mode: mergebot.ModeStage, Size: 4, PassAt: now,
		Judgement: storetest.Judgement(t, database.Pool, now), Members: []mergebot.Member{{Number: 2, Head: strings.Repeat("b", 40)}}}
	records := mergebotstore.New(database.Pool)
	if ok, err := records.RecordGroup(ctx, group); err != nil || !ok {
		t.Fatalf("record the group: %t %v", ok, err)
	}
	staging := mergebot.Staging{Repo: group.Repo, ID: uuid.Must(uuid.NewV7()), Group: group.ID, BaseSHA: group.BaseSHA, Members: group.Members}
	if ok, err := records.StartStaging(ctx, staging, nil); err != nil || !ok {
		t.Fatalf("start the staging: %t %v", ok, err)
	}
	left := mergebot.StagingLeft{Repo: group.Repo, Staging: staging.ID, Number: 2, Head: group.Members[0].Head, Reason: mergebot.LeftConflict, Test: "pkg/x.go"}
	if ok, err := records.EndStaging(ctx, staging.Repo, staging.ID, 0, 0, mergebot.StagingConflict, []mergebot.StagingLeft{left}, nil, mergebot.ModeStage); err != nil || !ok {
		t.Fatalf("end the staging: %t %v", ok, err)
	}
	return left
}

func TestShutdownWaitsForTheMergeBotsHeldTellBeforeItClosesThePool(t *testing.T) {
	t.Parallel()
	router := newInterruptRouter(t, agentstream.NewMemory())
	database := router.database
	left := seedUntoldDeparture(t, database)
	if _, err := database.Pool.Exec(t.Context(), `create table held_tell_writes (staging text not null, number int not null)`); err != nil {
		t.Fatal(err)
	}
	teller := &heldTeller{pool: database.Pool, entered: make(chan struct{}), release: make(chan struct{}), wrote: make(chan error, 1)}
	releaseTeller := sync.OnceFunc(func() { close(teller.release) })
	t.Cleanup(releaseTeller)
	bot := newMergeBot(bootConfig{MergeBotModes: mergebot.Modes{left.Repo: mergebot.ModeStage}, MergeBotGroupSizes: mergebot.GroupSizes{left.Repo: 4}},
		database.Pool, nil, core.Deps{Store: database}, conflicts.NewClient("http://127.0.0.1:1", nil), mergeBotWriter{})
	bot.Teller = teller

	state := shutdownStateOf(router)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	state.startMergeBot(ctx, bot, []string{left.Repo})
	bot.OnEvaluation(ctx, left.Repo, mergewindow.Snapshot{}, mergewindow.Evaluation{})
	testwait.Receive(t, "the merge bot's tell of the staging departure, held before it takes a connection", teller.entered)

	cancel()
	router.stop()
	exitDeadline := time.Now().Add(stopGrace - shutdownExitReserve)
	router.background.ArmExit(exitDeadline)
	ids, done := make(chan uint64, 1), make(chan struct{})
	go func() {
		defer close(done)
		ids <- goroutinetest.ID()
		shutdown(clock.Real(), state.planShutdown(new(sync.WaitGroup), nil, func() {}), exitDeadline)
	}()
	t.Cleanup(func() {
		releaseTeller()
		testwait.Receive(t, "shutdown to return at the test's end", done)
	})
	pkg := reflect.TypeFor[startupState]().PkgPath() + "."
	joins := fmt.Sprintf("created by %sstartJoins in goroutine %d\n", pkg, testwait.Receive(t, "the shutdown to start", ids))
	trace := testwait.UntilPolling(t, 100*time.Millisecond, "shutdown's merge_bot step to wait on the merge bot's loop", func() (string, bool) {
		select {
		case <-done:
			t.Fatal("shutdown returned with the merge bot's tell still held")
		default:
		}
		for _, stack := range goroutinetest.Traces() {
			if strings.Contains(stack, joins) && strings.Contains(stack, pkg+"(*startupState).startMergeBot.func1()") && strings.Contains(stack, pkg+"waitForJob(") {
				return stack, true
			}
		}
		return "", false
	})
	t.Logf("shutdown's joins wait in the merge_bot step:\n%s", trace)
	if _, err := database.Pool.Exec(context.Background(), "select 1"); err != nil {
		t.Fatalf("the pool closed while the merge bot's tell was held: %v", err)
	}

	releaseTeller()
	if err := testwait.Receive(t, "the held tell's write through the pool once released", teller.wrote); err != nil {
		t.Fatalf("the merge bot's tell could not write once released, so the pool closed under it: %v", err)
	}
	testwait.Receive(t, "shutdown to return once the merge bot returned", done)
	if _, err := database.Pool.Exec(context.Background(), "select 1"); err == nil {
		t.Fatal("shutdown left the pool open after the merge bot returned")
	}
}
