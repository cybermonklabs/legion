package main

import (
	"errors"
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
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	bot := newMergeBot(mergebot.Modes{"acme/widgets": mergebot.ModePrint, "acme/gadgets": mergebot.ModeOff}, mergebot.GroupSizes{"acme/widgets": 4}, database.Pool, nil, api.Deps{Store: database}, nil)
	evaluator := mergeWindowEvaluator(bootConfig{}, database.Pool, nil, repos, bot, delivery.NewAttributor(refs.Renames{}), nil)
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
}

func TestMergeBotLoopStartsOnlyForConfiguredPrintRepos(t *testing.T) {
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

// The bot's issue reader receives the request store just as production does, but its
// background call has no viewer. Exercise the issue, Verification and plan reads.
func TestTheMergeBotGateReaderRunsAsSystemWorkWithoutAViewer(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee) values ('BOT', 'Bot', 'alice');
		insert into issues (key, project_key, number, title, status, created_by, rank)
		values ('BOT-1', 'BOT', 1, 'A background read', 'todo', '{"kind":"system","id":"bot-test"}', 'a0');
		update projects set visibility = 'private', owner = 'alice' where key = 'BOT'`); err != nil {
		t.Fatal(err)
	}
	requests := storetest.Request(t, database)
	bot := newMergeBot(nil, nil, database.Pool, nil, api.Deps{Store: requests, System: database}, nil)
	// The same bare context is refused without the background reader's mark.
	var exists bool
	if err := requests.Pool.QueryRow(t.Context(), `select true from issues where key = 'BOT-1'`).Scan(&exists); !errors.Is(err, store.ErrNoViewer) {
		t.Fatalf("unmarked request-store read = %v; want ErrNoViewer", err)
	}
	results, err := bot.Results(t.Context(), "BOT-1", strings.Repeat("1", 40), "acme/widgets", strings.Repeat("b", 40))
	if err != nil {
		t.Fatalf("background GateReader = %v; it must read without ErrNoViewer", err)
	}
	if results.AcceptanceRequired || !results.Read || len(results.Failing) != 0 {
		t.Fatalf("background GateReader = %+v; an issue with no Verification or acceptance plan needs no checks", results)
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

func TestMergeBotBootBarrierIsScopedToPrint(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		modes mergebot.Modes
		print bool
	}{
		{"default off", nil, false},
		{"every repository off", mergebot.Modes{mergewindowtest.Repo: mergebot.ModeOff, "o/other": mergebot.ModeOff}, false},
		{"one repository print", mergebot.Modes{mergewindowtest.Repo: mergebot.ModePrint, "o/other": mergebot.ModeOff}, true},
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
			attributor := delivery.NewAttributor(refs.Renames{}).WithMergeWindow(repos).WithMergeableReadSince(since)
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
			if row.print {
				wantBefore, wantReads = mergewindow.MergeableUnknown, 1
			}
			if before.PullRequests[0].Mergeable != wantBefore || after.PullRequests[0].Mergeable != mergewindow.MergeableYes ||
				reads != wantReads || since.IsZero() == row.print {
				t.Fatalf("print=%t: before=%q after=%q mergeability queries=%d barrier=%v; want before=%q after=MERGEABLE queries=%d",
					row.print, before.PullRequests[0].Mergeable, after.PullRequests[0].Mergeable, reads, since, wantBefore, wantReads)
			}
		})
	}
}

func TestMergeableBootTransportKeepsIdleConnectionsWhenAnotherServerCloses(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)
	client := &http.Client{Transport: newMergeableBootTransport(t)}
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
