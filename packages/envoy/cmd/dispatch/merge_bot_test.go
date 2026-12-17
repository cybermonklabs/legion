package main

import (
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The boot's merge window evaluator (mergeWindowEvaluator) hands each evaluation of a pass that
// judges a repository to the boot's merge bot (newMergeBot): an evaluation of acme/widgets, which
// the modes name print, that frees a pull request meeting every readiness fact records one group
// holding it at the bot's step, and the same evaluation of acme/gadgets, which they name off,
// records nothing. An evaluator whose hook is not the bot fails, and so does a bot that records in
// mode off.
func TestTheBootsEvaluatorHandsEachJudgedEvaluationToTheMergeBot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	repos := []string{"acme/widgets", "acme/gadgets"}
	bot := newMergeBot(bootConfig{MergeBotModes: mergebot.Modes{"acme/widgets": mergebot.ModePrint, "acme/gadgets": mergebot.ModeOff},
		MergeBotGroupSizes: mergebot.GroupSizes{"acme/widgets": 4}}, database.Pool, nil, api.Deps{Store: database}, nil)
	evaluator := mergeWindowEvaluator(bootConfig{}, database.Pool, nil, repos, bot, delivery.NewAttributor(), nil)
	if evaluator.OnEvaluation == nil || evaluator.OnPass == nil || evaluator.WantsJudgement == nil {
		t.Fatal("the boot's evaluator does not forward evaluations, lease-held passes and mode policy")
	}
	if !evaluator.WantsJudgement("acme/widgets") || evaluator.WantsJudgement("acme/gadgets") || evaluator.WantsJudgement("acme/unconfigured") {
		t.Fatal("the boot requests bot judgements outside configured print mode")
	}
	head := strings.Repeat("1", 40)
	pr := mergewindow.PullRequest{Number: 7, Head: head, FactsHead: head, ChecksHead: head, HeadRef: "b7", BaseRef: "main",
		Approvals: []mergewindow.Approval{{Reviewer: "alice", Commit: head, Proof: mergewindow.Readiness{Ready: true}}}, SuccessfulChecks: []string{mergebot.CIOKCheck, "pr-title", "private-names"},
		Mergeable: mergewindow.MergeableYes, Rank: mergewindow.DeliveryRank{Known: true}}
	var passAt time.Time
	if err := database.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&passAt); err != nil {
		t.Fatal(err)
	}
	// The window's complete read of acme/widgets found a merge_queue rule; the bot takes its room
	// from that record (mergebotstore.QueueSettings), and builds no group while it reads none.
	if _, err := database.Pool.Exec(t.Context(), `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at, max_entries_to_build, max_entries_to_merge)
		values ('acme/widgets', 'main', $1, '{}', now(), 50, 50)`, strings.Repeat("b", 40)); err != nil {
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
	if req.URL.Path == "/graphql" {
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

func TestMergeableBootTransportKeepsIdleConnectionsWhenAnotherServerCloses(t *testing.T) {
	t.Parallel()
	requireIdleConnectionOutlivesAnotherServersClose(t, &http.Client{Transport: newMergeableBootTransport(t)})
}

// The package's shared requests (dispatchTestClient) keep their idle connections when another test's
// server closes, as the package's parallel tests close theirs beside them.
func TestTheSharedTestClientKeepsIdleConnectionsWhenAnotherServerCloses(t *testing.T) {
	t.Parallel()
	requireIdleConnectionOutlivesAnotherServersClose(t, dispatchTestClient)
}

// requireIdleConnectionOutlivesAnotherServersClose fails t unless client's request to a server that
// answers with no body reuses the connection of the request before it, after another
// httptest.Server has closed in between: Close closes http.DefaultTransport's idle connections.
func requireIdleConnectionOutlivesAnotherServersClose(t *testing.T, client *http.Client) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)
	send := func() bool {
		t.Helper()
		var reused atomic.Bool
		ctx := httptrace.WithClientTrace(testwait.Context(t), &httptrace.ClientTrace{
			GotConn: func(info httptrace.GotConnInfo) { reused.Store(info.Reused) },
		})
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		if err := response.Body.Close(); err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != http.StatusNoContent {
			t.Fatalf("request status=%d, want 204", response.StatusCode)
		}
		return reused.Load()
	}
	send()
	other := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(other.Close)
	other.Close()
	if !send() {
		t.Fatal("another server's Close discarded this client's idle connection")
	}
}
