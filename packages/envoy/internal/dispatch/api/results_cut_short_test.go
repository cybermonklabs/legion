package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const cutShortCommits = 17

type cutShortHolds struct {
	held    chan string
	release chan struct{}
	open    func()
}

func newCutShortHolds(t *testing.T) *cutShortHolds {
	t.Helper()
	h := &cutShortHolds{held: make(chan string, 4*cutShortCommits), release: make(chan struct{})}
	h.open = sync.OnceFunc(func() { close(h.release) })
	testcleanup.Add(t, h.open)
	return h
}

func (h *cutShortHolds) hold(ctx context.Context, id string) {
	h.held <- id
	select {
	case <-h.release:
	case <-ctx.Done():
	}
}

func (h *cutShortHolds) releaseAll() { h.open() }

type cutShortGitHub struct {
	*cutShortHolds
	mu       sync.Mutex
	issue    string
	free     int
	answered []string
	asked    map[string]int
}

func newCutShortGitHub(t *testing.T, issue string, free int) *cutShortGitHub {
	t.Helper()
	return &cutShortGitHub{cutShortHolds: newCutShortHolds(t), issue: issue, free: free, asked: map[string]int{}}
}

func (g *cutShortGitHub) answer(ctx context.Context) func(repo, sha string) string {
	return func(repo, sha string) string {
		g.mu.Lock()
		g.asked[sha]++
		atOnce := len(g.answered) < g.free
		if atOnce {
			g.answered = append(g.answered, sha)
		}
		g.mu.Unlock()
		if !atOnce {
			g.hold(ctx, sha)
		}
		return openPullAt(97, g.issue)(repo, newHeadCommit)
	}
}

func (g *cutShortGitHub) answeredAtOnce() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.answered)
}

func (g *cutShortGitHub) askedFrom() map[string]int {
	g.mu.Lock()
	defer g.mu.Unlock()
	asked := g.asked
	g.asked = map[string]int{}
	return asked
}

func cutShort(t *testing.T, handler http.Handler, request *http.Request, held <-chan string, fake *commitPullsFake, want int, end func()) int {
	t.Helper()
	ctx, cancel := context.WithCancel(request.Context())
	defer cancel()
	request = request.WithContext(ctx)
	done := make(chan struct{})
	go func() { handler.ServeHTTP(httptest.NewRecorder(), request); close(done) }()
	for range want {
		testwait.Receive(t, "the read's asks to be held at GitHub", held)
	}
	sent := fake.sent()
	cancel()
	if end != nil {
		end()
	}
	testwait.Receive(t, "the read cut short to return", done)
	return sent
}

func passTheDeadline(t *testing.T, clock *clocktest.Fake) {
	t.Helper()
	awaitArmedAt(t, clock, "the results read's GitHub deadline", historyClockStart.Add(testHistoryDeadline))
	clock.Advance(testHistoryDeadline)
}

func passTheFetchesBound(t *testing.T, clock *clocktest.Fake) {
	t.Helper()
	bound := testHistoryDeadline + keepFetchedBound
	awaitArmedAt(t, clock, "the read's fetches' lifetime bound", historyClockStart.Add(bound))
	clock.Advance(bound)
}

func cutShortIssue(t *testing.T, handler http.Handler, served *server, project string) (string, []string, []string) {
	t.Helper()
	issue := issueInRepository(t, handler, project, parityRepo, "A read its caller leaves")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", parityBeforeMergeCheck)
	commits, ids := latencyResults(t, handler, issue.Key, "k1", cutShortCommits)
	awaitBackgroundWrites(t, served)
	return issue.Key, commits, ids
}

// TestACutReadStartsNoFetchOnceItsCallerHasGoneAndEndsItsFetchesAtTheirBound: a writer's read whose
// fetches GitHub holds loses its caller. It starts no fetch after that, and its fetches, which run
// on past their caller, end at their own lifetime bound (keepFetchedBound past the read's GitHub
// deadline): once the bound has passed and GitHub answers the held asks, Dispatch sends GitHub
// nothing more.
func TestACutReadStartsNoFetchOnceItsCallerHasGoneAndEndsItsFetchesAtTheirBound(t *testing.T) {
	t.Parallel()
	standIn := newReadThroughStandIn(t, parityRepo)
	clock := clocktest.New(historyClockStart)
	handler, _, served := standIn.process(t, nil, onTheClock(clock, resultsReadConcurrency))
	standingResultsClock(served)
	issue, _, _ := cutShortIssue(t, handler, served, "GONE")
	github := newCutShortGitHub(t, issue, 0)
	standIn.fake.answers(github.answer(t.Context()))
	request := newDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice")
	sent := cutShort(t, handler, request, github.held, standIn.fake, resultsReadConcurrency, func() { passTheFetchesBound(t, clock) })
	github.releaseAll()
	awaitBackgroundWrites(t, served)
	if late := standIn.fake.sent() - sent; late != 0 {
		t.Errorf("Dispatch sent GitHub %d requests after the read's caller had gone and its fetches' bound had passed, want none", late)
	}
}

// If this test fails because it is brittle, delete it.
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // the second read measures the daemon's ten-second HTTP client deadline (deadlineResults).
func TestAReadCutShortKeepsWhatItFetchedAndWhatLandsWithinItsDeadlineForEveryProcess(t *testing.T) {
	standIn := newReadThroughStandIn(t, parityRepo)
	first, database, firstServed := standIn.process(t, nil)
	firstServed.resultsCallSlots = resultsReadConcurrency
	clock := standingResultsClock(firstServed)
	issue, commits, ids := cutShortIssue(t, first, firstServed, "CUT")
	github := newCutShortGitHub(t, issue, resultsReadConcurrency)
	standIn.fake.answers(github.answer(t.Context()))
	request := newDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice")
	cutShort(t, first, request, github.held, standIn.fake, resultsReadConcurrency, github.releaseAll)
	awaitBackgroundWrites(t, firstServed)
	var stored bool
	if err := database.Pool.QueryRow(t.Context(), `
		select exists (
			select 1 from pull_request_heads
			where repo = $1 and number = 97 and head_sha = $2 and issue_key = $3 and attribution_complete
		)
	`, parityRepo, newHeadCommit, issue).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if !stored {
		t.Fatal("the cut read did not store pull request 97's attributed head")
	}
	if answered := github.answeredAtOnce(); len(answered) != resultsReadConcurrency {
		t.Fatalf("GitHub answered %d commits before the cut, want %d", len(answered), resultsReadConcurrency)
	}
	kept := github.askedFrom()
	if len(kept) != 2*resultsReadConcurrency {
		t.Errorf("the cut read asked GitHub about %d commits, want the %d its fetches asked before the cut", len(kept), 2*resultsReadConcurrency)
	}
	for sha, times := range kept {
		if times != 1 {
			t.Errorf("the cut read asked GitHub about %s %d times, want once", sha, times)
		}
	}

	second, _, secondServed := standIn.process(t, database)
	secondServed.resultsClock = clock.Now
	read := deadlineResults(t, second, issue, "the second process's read")
	asked := github.askedFrom()
	for _, sha := range commits {
		_, fetched := kept[sha]
		want := 1
		if fetched {
			want = 0
		}
		if asked[sha] != want {
			t.Errorf("the second process asked GitHub about %s %d times, want %d (fetched by the cut read: %t)", sha, asked[sha], want, fetched)
		}
	}
	assertLatencyResults(t, read, "k1", ids, model.CommitOtherCommit)
	if got := parityBases(checkOf(t, read, "k1")); !slices.Equal(got, []string{fmt.Sprintf("pull request 97 at %.7s", newHeadCommit)}) {
		t.Errorf("the second process compared k1 with %v, want pull request 97's head", got)
	}
}

func readOnlyCutShortRig(t *testing.T, project string) (*brokerTokenRig, readThroughStandIn, *parityPair, string) {
	t.Helper()
	standIn := newReadThroughStandIn(t, parityRepo)
	pair := newParityIdentity(t, standIn.pem)
	rig := newBrokerTokenRigOn(t, testServerOptions{
		app:              &auth.AppConfig{ClientID: "Iv1.test", PEM: standIn.pem},
		githubAPIBase:    standIn.upstream,
		resultsCallSlots: resultsReadConcurrency,
	})
	rig.broker.Says(parityWriterToken, pair.writing)
	rig.broker.Says(parityReadOnlyToken, pair.narrowed)
	standingResultsClock(rig.served)
	issue, _, _ := cutShortIssue(t, rig.handler, rig.served, project)
	return rig, standIn, pair, issue
}

func TestAReadOnlyReadCutShortKeepsNothing(t *testing.T) {
	t.Parallel()
	rig, standIn, pair, issue := readOnlyCutShortRig(t, "NARROW")
	github := newCutShortGitHub(t, issue, resultsReadConcurrency)
	standIn.fake.answers(github.answer(t.Context()))
	found := parityStored(t, rig.database)
	request := pair.caller.presenting(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", parityReadOnlyToken, nil)
	cutShort(t, rig.handler, request, github.held, standIn.fake, resultsReadConcurrency, nil)
	github.releaseAll()
	awaitBackgroundWrites(t, rig.served)
	if left := parityStored(t, rig.database); left != found {
		t.Errorf("the read-only read cut short changed the stored rows; it found\n%s\nand left\n%s", found, left)
	}
}

func TestAFetchTheReadsDeadlineInterruptedIsNotKept(t *testing.T) {
	t.Parallel()
	standIn := newReadThroughStandIn(t, parityRepo)
	clock := clocktest.New(historyClockStart)
	handler, database, served := standIn.process(t, nil, onTheClock(clock, 0))
	stamps := standingResultsClock(served)
	issue, commits, _ := cutShortIssue(t, handler, served, "MID")
	standIn.fake.answers(func(_, sha string) string { return "[" + parityOpenPullTitled(97, sha, "Tidy the build") + "]" })
	holds := newCutShortHolds(t)
	standIn.fake.listsCommits(func(repo, number string) string {
		holds.hold(t.Context(), number)
		return standIn.fake.heads.commitList(repo, number)
	})
	request := newDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice")
	cutShort(t, handler, request, holds.held, standIn.fake, 1, func() { passTheDeadline(t, clock) })
	holds.releaseAll()
	awaitBackgroundWrites(t, served)
	answered, err := delivery.AnsweredCommitPulls(t.Context(), database.Pool, commits, stamps.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(answered) != 0 {
		t.Errorf("the read cut short recorded %v answered for every process, want nothing recorded", answered)
	}
	var attributed bool
	if err := database.Pool.QueryRow(t.Context(), `
		select exists (select 1 from pull_request_heads where repo = $1 and number = 97 and attribution_complete)
	`, parityRepo).Scan(&attributed); err != nil {
		t.Fatal(err)
	}
	if attributed {
		t.Error("the read cut short stored pull request 97 attributed, from a history read its deadline interrupted")
	}
	for _, sha := range commits {
		if hold := served.commitPulls.Held(parityRepo, sha, stamps.Now()); hold != delivery.CommitPullUnheld {
			t.Errorf("the read cut short left %s held %v, want unheld", sha, hold)
		}
	}
	spent := standIn.fake.asks(parityRepo)
	readResults(t, handler, issue)
	if asked := standIn.fake.asks(parityRepo) - spent; asked != cutShortCommits {
		t.Errorf("the next read asked GitHub about the commits %d times, want once each of %d", asked, cutShortCommits)
	}
}

const (
	cutReadSlots   = 2
	cutReadCommits = 4
)

const cutQuietSpan = 500 * time.Millisecond

// TestTheKeepPassStoresTheAnswersThatLandBeforeItsFetchesBoundAndNothingItEnded: a writer's read
// with two fetches held at GitHub loses its caller. GitHub answers the first before the fetches'
// lifetime bound, and the keep pass stores that answer whole with its answered mark, so a second
// process asks nothing about that commit; the bound ends the second fetch, which the keep pass
// stores nothing of, releasing its claim, so a second process asks about that commit again.
func TestTheKeepPassStoresTheAnswersThatLandBeforeItsFetchesBoundAndNothingItEnded(t *testing.T) {
	t.Parallel()
	t.Run("a writer's read", func(t *testing.T) {
		standIn := newReadThroughStandIn(t, parityRepo)
		clock := clocktest.New(historyClockStart)
		first, database, served := standIn.process(t, nil, onTheClock(clock, cutReadSlots))
		stamps := standingResultsClock(served)
		issue := issueInRepository(t, first, "LAND", parityRepo, "A read its caller leaves").Key
		uploadDocument(t, first, "/api/v1/issues/"+issue, "verification.md", parityBeforeMergeCheck)
		commits, _ := latencyResults(t, first, issue, "k1", cutReadCommits)
		awaitBackgroundWrites(t, served)
		landing, cut := newCutShortHolds(t), newCutShortHolds(t)
		var mu sync.Mutex
		asked, asks := map[string]int{}, 0
		unstarted := make(chan string, cutReadCommits)
		standIn.fake.answers(func(repo, sha string) string {
			mu.Lock()
			asked[sha]++
			asks++
			ask := asks
			mu.Unlock()
			switch ask {
			case 1:
				landing.hold(t.Context(), sha)
			case 2:
				cut.hold(t.Context(), sha)
			default:
				select {
				case unstarted <- sha:
				default:
				}
			}
			return openPullAt(97, issue)(repo, newHeadCommit)
		})
		askedFrom := func() map[string]int {
			mu.Lock()
			defer mu.Unlock()
			counted := asked
			asked = map[string]int{}
			return counted
		}
		landed := make(chan string, cutReadCommits)
		served.resultsFetched = func(_, sha string) { landed <- sha }
		request := newDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice")
		ctx, leave := context.WithCancel(request.Context())
		defer leave()
		request = request.WithContext(ctx)
		done := make(chan struct{})
		go func() { first.ServeHTTP(httptest.NewRecorder(), request); close(done) }()
		landingSHA := testwait.Receive(t, "GitHub to hold the read's first ask", landing.held)
		cutSHA := testwait.Receive(t, "GitHub to hold the read's second ask", cut.held)
		awaitArmedAt(t, clock, "the results read's GitHub deadline", historyClockStart.Add(testHistoryDeadline))
		if fetchesEnd := historyClockStart.Add(testHistoryDeadline + keepFetchedBound); !slices.ContainsFunc(clock.Armed(), fetchesEnd.Equal) {
			t.Errorf("the read's fetches armed no end of their own for %s, keepFetchedBound past its GitHub deadline; armed: %v", fetchesEnd.Format(time.RFC3339), clock.Armed())
		}
		const leaving = 10 * time.Second
		clock.Advance(leaving)
		askedFrom()
		leave()
		landing.releaseAll()
		for sha := ""; sha != landingSHA; {
			sha = testwait.Receive(t, "the released ask's fetch to land", landed)
		}
		testwait.Quiet(t, "an ask about a commit the cut read had not started", unstarted, cutQuietSpan,
			"a fetch the cut read refuses to start reports nothing: an ask through the slot the released ask freed is the only sign it started")
		clock.Advance(testHistoryDeadline + keepFetchedBound - leaving)
		testwait.Receive(t, "the cut read to return", done)

		for sha := range askedFrom() {
			if sha != landingSHA && sha != cutSHA {
				t.Errorf("the cut read asked GitHub about %s after its caller had gone, want only %s and %s, whose fetches were in flight at the cut", sha, landingSHA, cutSHA)
			}
		}
		now := stamps.Now()
		answered, err := delivery.AnsweredCommitPulls(t.Context(), database.Pool, commits, now)
		if err != nil {
			t.Fatal(err)
		}
		if _, whole := answered[[2]string{strings.ToLower(parityRepo), landingSHA}]; !whole || len(answered) != 1 {
			t.Errorf("the cut read recorded %v answered with the whole-answer marker, want only %s, whose answer landed within its deadline", answered, landingSHA)
		}
		var stored bool
		if err := database.Pool.QueryRow(t.Context(), `
			select exists (
				select 1 from pull_request_heads
				where repo = $1 and number = 97 and head_sha = $2 and issue_key = $3 and attribution_complete
			)
		`, parityRepo, newHeadCommit, issue).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if !stored {
			t.Error("the cut read did not store pull request 97 attributed, from the answer that landed within its deadline")
		}
		if held := served.commitPulls.Held(parityRepo, landingSHA, now); held == delivery.CommitPullFailed {
			t.Errorf("the cut read failed the claim on %s, whose answer landed within its deadline", landingSHA)
		}
		if held := served.commitPulls.Held(parityRepo, cutSHA, now); held != delivery.CommitPullUnheld {
			t.Errorf("the cut read left %s, whose ask its fetches' lifetime bound ended, held %v, want its claim released", cutSHA, held)
		}

		second, _, secondServed := standIn.process(t, database)
		secondServed.resultsClock = stamps.Now
		readResults(t, second, issue)
		again := askedFrom()
		for _, sha := range commits {
			want := 1
			if sha == landingSHA {
				want = 0
			}
			if again[sha] != want {
				t.Errorf("the second process asked GitHub about %s %d times, want %d (landed before the cut read's fetches' bound: %t)", sha, again[sha], want, want == 0)
			}
		}
	})
}

// TestAReadOnlyCutReadSendsNothingOnceItsCallerHasGone: a read-only caller's read whose fetches
// GitHub holds loses its caller, and once GitHub answers the held asks Dispatch sends it nothing
// more.
func TestAReadOnlyCutReadSendsNothingOnceItsCallerHasGone(t *testing.T) {
	t.Parallel()
	t.Run("a read-only caller's read", func(t *testing.T) {
		rig, standIn, pair, issue := readOnlyCutShortRig(t, "SHUT")
		github := newCutShortGitHub(t, issue, 0)
		standIn.fake.answers(github.answer(t.Context()))
		request := pair.caller.presenting(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", parityReadOnlyToken, nil)
		sent := cutShort(t, rig.handler, request, github.held, standIn.fake, resultsReadConcurrency, github.releaseAll)
		awaitBackgroundWrites(t, rig.served)
		if late := standIn.fake.sent() - sent; late != 0 {
			t.Errorf("the read-only caller's read sent GitHub %d requests after its caller had gone, want none", late)
		}
	})
}

func TestKeptAnswersDiscardAFetchedAnswerAtAHeadTheyAlreadyStored(t *testing.T) {
	t.Parallel()
	standIn := newReadThroughStandIn(t, parityRepo)
	first, database, served := standIn.process(t, nil)
	clock := standingResultsClock(served)
	issue := issueInRepository(t, first, "ORDER", parityRepo, "Kept answers in walk order").Key
	uploadDocument(t, first, "/api/v1/issues/"+issue, "verification.md", parityBeforeMergeCheck)
	commits, _ := latencyResults(t, first, issue, "k1", 2)
	awaitBackgroundWrites(t, served)
	standIn.fake.answers(func(repo, sha string) string {
		head := commits[1]
		if sha == commits[1] {
			head = commits[0]
		}
		return openPullAt(97, issue)(repo, head)
	})
	standIn.fake.listsCommits(func(string, string) string { return commitListAt(commits[0]) })
	holds := newCutShortHolds(t)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served.resultsFetched = func(_, sha string) { holds.hold(r.Context(), "the landed fetch of "+sha) }
		first.ServeHTTP(w, r)
	})
	request := newDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice")
	cutShort(t, handler, request, holds.held, standIn.fake, len(commits), nil)
	served.resultsFetched = nil
	holds.releaseAll()
	var head string
	if err := database.Pool.QueryRow(t.Context(), `
		select head_sha from pull_request_heads where repo = $1 and number = 97
	`, parityRepo).Scan(&head); err != nil {
		t.Fatal(err)
	}
	if head != commits[0] {
		t.Errorf("the kept answers left head %s, want the first answer's %s", head, commits[0])
	}
	if held := served.commitPulls.Held(parityRepo, commits[0], clock.Now()); held != delivery.CommitPullUnheld {
		t.Errorf("the discarded answer left its commit held %v, want unheld", held)
	}
	if got := served.commitPulls.Completions(); got != 1 {
		t.Errorf("the kept answers completed %d claims, want only the first answer's one", got)
	}
	second, _, secondServed := standIn.process(t, database)
	secondServed.resultsClock = clock.Now
	spent := standIn.fake.asks(parityRepo)
	readResults(t, second, issue)
	if asked := standIn.fake.asks(parityRepo) - spent; asked != 0 {
		t.Errorf("the next process asked about the stored head or the answered commit %d times, want none", asked)
	}
}

func TestACompletedEmptyAnswerHoldsEveryProcessUntilItsSpanEnds(t *testing.T) {
	t.Parallel()
	standIn := newReadThroughStandIn(t, parityRepo)
	first, database, served := standIn.process(t, nil)
	clock := standingResultsClock(served)
	issue := issueInRepository(t, first, "EMPTY", parityRepo, "No pull request yet").Key
	uploadDocument(t, first, "/api/v1/issues/"+issue, "verification.md", parityBeforeMergeCheck)
	latencyResults(t, first, issue, "k1", 1)
	awaitBackgroundWrites(t, served)
	standIn.fake.answers(func(_, _ string) string { return `[]` })
	spent := standIn.fake.asks(parityRepo)
	readResults(t, first, issue)
	if asked := standIn.fake.asks(parityRepo) - spent; asked != 1 {
		t.Fatalf("the first process asked about the commit %d times, want once", asked)
	}
	second, _, secondServed := standIn.process(t, database)
	secondServed.resultsClock = clock.Now
	spent = standIn.fake.asks(parityRepo)
	readResults(t, second, issue)
	if asked := standIn.fake.asks(parityRepo) - spent; asked != 0 {
		t.Errorf("the second process asked about the completed commit %d times before its span ended, want none", asked)
	}
	clock.Advance(delivery.CommitPullReadStaleAfter)
	spent = standIn.fake.asks(parityRepo)
	readResults(t, second, issue)
	if asked := standIn.fake.asks(parityRepo) - spent; asked != 1 {
		t.Errorf("the second process asked about the completed commit %d times at the end of its span, want once", asked)
	}
}

func TestALateHolderCannotRecordAnAnswerOverAReplacementFailure(t *testing.T) {
	t.Parallel()
	handler, database, served, fake := readThroughGitHub(t, parityRepo)
	clock := standingResultsClock(served)
	issue := issueInRepository(t, handler, "LATE", parityRepo, "A replaced read-through claim").Key
	uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", parityBeforeMergeCheck)
	commits, _ := latencyResults(t, handler, issue, "k1", 1)
	awaitBackgroundWrites(t, served)
	fake.answers(func(repo, _ string) string { return openPullAt(97, issue)(repo, newHeadCommit) })
	served.resultsClaimed = func(_ context.Context, repo, sha string) {
		clock.Advance(delivery.CommitPullReadStaleAfter)
		again := clock.Now()
		if !served.commitPulls.Claim(repo, sha, again) {
			t.Fatal("the replacement holder was refused after the first claim lapsed")
		}
		served.commitPulls.Fail(repo, sha, again, delivery.EarlierRead{By: "the replacement holder", At: again}, errors.New("status 502"))
	}
	readResults(t, handler, issue)
	served.resultsClaimed = nil
	answered, err := delivery.AnsweredCommitPulls(t.Context(), database.Pool, commits, clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(answered) != 0 {
		t.Errorf("the late holder recorded shared answers over the replacement failure: %v", answered)
	}
	if held := served.commitPulls.Held(parityRepo, commits[0], clock.Now()); held != delivery.CommitPullFailed {
		t.Errorf("the late holder changed the replacement failure to %v", held)
	}
	if got := served.commitPulls.Completions(); got != 0 {
		t.Errorf("the rejected completion was counted %d times, want none", got)
	}
}

func TestAnAnswerStoredAsTheCallerLeavesIsRecordedForEveryProcess(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"settled head", "completed empty"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			standIn := newReadThroughStandIn(t, parityRepo)
			first, database, served := standIn.process(t, nil)
			clock := standingResultsClock(served)
			issue := issueInRepository(t, first, "STORED", parityRepo, "A stored answer whose caller left").Key
			uploadDocument(t, first, "/api/v1/issues/"+issue, "verification.md", parityBeforeMergeCheck)
			latencyResults(t, first, issue, "k1", 1)
			awaitBackgroundWrites(t, served)
			standIn.fake.answers(func(repo, _ string) string {
				if kind == "completed empty" {
					return `[]`
				}
				return openPullAt(97, issue)(repo, newHeadCommit)
			})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			stored := false
			served.resultsStored = func(_ context.Context, _, _ string) { stored = true; cancel() }
			request := newDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice").WithContext(ctx)
			first.ServeHTTP(httptest.NewRecorder(), request)
			served.resultsStored = nil
			if !stored {
				t.Fatal("the read did not reach its completed store")
			}
			awaitBackgroundWrites(t, served)
			second, _, secondServed := standIn.process(t, database)
			secondServed.resultsClock = clock.Now
			spent := standIn.fake.asks(parityRepo)
			readResults(t, second, issue)
			if asked := standIn.fake.asks(parityRepo) - spent; asked != 0 {
				t.Errorf("the second process asked about the already-stored answer %d times, want none", asked)
			}
		})
	}
}

type commitPullsCut struct {
	name, project string
	plant         func(rig *diagnosticsRig) string
	before        func(t *testing.T, rig *diagnosticsRig, mark int)
	refused       int
	wants         []causeWant
	failed        bool
}

var (
	unheadedPulls       = pullsKey(parityRepo, unheadedCommit)
	historyPastDeadline = causeWant{dependencyHistory, map[string]any{"repo": parityRepo, "number": float64(62)}, githubDeadlineCause}
)

func cutCommitPullsAsks(t *testing.T, rows []commitPullsCut) {
	t.Helper()
	appKey := fixtureAppPEM(t)
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			clock := clocktest.New(historyClockStart)
			rig := newDiagnosticsRig(t, appKey, row.project, onTheClock(clock, 0))
			rig.upload(t, parityBeforeMergeCheck)
			rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
			cut := row.plant(rig)
			if row.refused != 0 {
				refuseHeadWrites(t, rig.stack.rig.database, row.refused)
			}
			arrived := make(chan struct{}, 1)
			if cut != "" {
				rig.github.holds(func(_ http.ResponseWriter, r *http.Request, key string) bool {
					if key != cut {
						return false
					}
					select {
					case arrived <- struct{}{}:
					default:
					}
					select {
					case <-r.Context().Done():
					case <-t.Context().Done():
					}
					return true
				})
			}
			mark := rig.logged.Len()
			response := rig.start(t, t.Context(), discoveryWriter)
			if cut != "" {
				testwait.Receive(t, "the first read's ask to be held at GitHub", arrived)
				if row.before != nil {
					row.before(t, rig, mark)
				}
				awaitArmedAt(t, clock, "the results read's GitHub deadline", historyClockStart.Add(testHistoryDeadline))
				clock.Advance(testHistoryDeadline)
			}
			read := rig.finish(t, testwait.Receive(t, "the first read's answer", response), discoveryWriter, "the first read")
			if row.refused != 0 {
				allowHeadWrites(t, rig.stack.rig.database)
			}
			lines := logtest.JSONLines(t, rig.logged.String()[mark:])
			rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
			for _, want := range row.wants {
				wantCause(t, lines, rig.logID(t, lines), want)
			}
			if held := rig.served.commitPulls.Held(parityRepo, unheadedCommit, rig.clock.now()); (held == delivery.CommitPullFailed) != row.failed {
				t.Errorf("after the first read %v holds %s, want a failed claim %v", held, unheadedCommit, row.failed)
			}
			answered, err := delivery.AnsweredCommitPulls(t.Context(), rig.stack.rig.database.Pool, []string{unheadedCommit}, rig.clock.now())
			if err != nil {
				t.Fatal(err)
			}
			if len(answered) != 0 {
				t.Errorf("the first read recorded %v answered for every process, want nothing recorded", answered)
			}
			for _, number := range []int{62, 63} {
				wantNoHistoryRow(t, rig.stack.rig.database, number)
			}
			if row.refused != 0 {
				logID := rig.logID(t, lines)
				for _, line := range lines {
					if line["log_id"] == logID && line["dependency"] == dependencyStore {
						t.Errorf("the first read tried the refused write of #%d, want none tried: a history its deadline stopped stores nothing: %v", row.refused, line)
					}
				}
			}
			rig.github.holds(nil)
			rig.github.answer(unheadedPulls, discoveryAnswered("[]"))
			want := 1
			if row.failed {
				want = 0
			}
			_, asked := rig.read(t, discoveryWriter, "the second read")
			wantAsked(t, asked, unheadedPulls, want)
		})
	}
}

func TestACommitPullsAskCutByTheReadsDeadlineReleasesTheClaim(t *testing.T) {
	t.Parallel()
	cutCommitPullsAsks(t, []commitPullsCut{
		{name: "the commit list of the pull request GitHub names at the commit held past the deadline", project: "CPE",
			plant: func(rig *diagnosticsRig) string {
				rig.namesUnattributedPull()
				return messagesKey(parityRepo, 62)
			},
			wants: []causeWant{historyPastDeadline}},
	})
}

func TestACommitListPastTheCommitCutByTheReadsDeadlineReleasesTheClaim(t *testing.T) {
	t.Parallel()
	cutCommitPullsAsks(t, []commitPullsCut{
		{name: "the commit list of the pull request GitHub names past the commit held past the deadline", project: "CPB",
			plant: func(rig *diagnosticsRig) string {
				rig.namesPullPast()
				return messagesKey(parityRepo, 62)
			},
			wants: []causeWant{historyPastDeadline}},
		{name: "the commit list of the pull request GitHub names past the commit held past the deadline, and its write refused", project: "CPD",
			plant: func(rig *diagnosticsRig) string {
				rig.namesPullPast()
				return messagesKey(parityRepo, 62)
			},
			refused: 62,
			wants:   []causeWant{historyPastDeadline}},
	})
}

func TestAHistoryAnswering500BesideACutAskFailsTheCommitPullsClaim(t *testing.T) {
	t.Parallel()
	cutCommitPullsAsks(t, []commitPullsCut{
		{name: "the commit list of one pull request GitHub names past the commit held past the deadline, and another's answering 500", project: "CPF",
			plant: func(rig *diagnosticsRig) string {
				rig.github.answer(unheadedPulls, discoveryAnswered("["+parityOpenPullTitled(63, pastHeadCommit, "Tidy the docs")+","+
					parityOpenPullTitled(62, pastHeadCommit, "Tidy the build")+"]"))
				rig.github.answer(messagesKey(parityRepo, 63), discoveryServerError)
				return messagesKey(parityRepo, 62)
			},
			before: failedHistoryLine(63),
			wants:  []causeWant{historyPastDeadline, {dependencyHistory, map[string]any{"repo": parityRepo, "number": float64(63)}, "500"}}, failed: true},
		{name: "the commit list of the pull request GitHub names at the commit held past the deadline, and that of one it names past it answering 500", project: "CPG",
			plant: func(rig *diagnosticsRig) string {
				rig.github.answer(unheadedPulls, discoveryAnswered("["+parityOpenPullTitled(63, pastHeadCommit, "Tidy the docs")+","+
					parityOpenPullTitled(62, unheadedCommit, "Tidy the build")+"]"))
				rig.github.answer(messagesKey(parityRepo, 63), discoveryServerError)
				return messagesKey(parityRepo, 62)
			},
			before: failedHistoryLine(63),
			wants:  []causeWant{{dependencyHistory, map[string]any{"repo": parityRepo, "number": float64(63)}, "500"}}, failed: true},
	})
}

func TestACommitPullsReadAnswering502AtEveryTryFailsTheClaim(t *testing.T) {
	t.Parallel()
	cutCommitPullsAsks(t, []commitPullsCut{
		{name: "the commit's pull requests answering 502 at every try", project: "CPC",
			plant: func(rig *diagnosticsRig) string {
				rig.github.answer(unheadedPulls, discoveryBadGateway)
				return ""
			},
			wants: []causeWant{{dependencyCommitPulls, map[string]any{"repo": parityRepo, "commit": unheadedCommit}, "502"}}, failed: true},
	})
}

func failedHistoryLine(number int) func(t *testing.T, rig *diagnosticsRig, mark int) {
	return func(t *testing.T, rig *diagnosticsRig, mark int) {
		testwait.Eventually(t, fmt.Sprintf("the line of #%d's history the first read could not read", number), func() bool {
			_, found := logtest.LineWhere(logtest.JSONLines(t, rig.logged.String()[mark:]), func(line map[string]any) bool {
				text, _ := line["error"].(string)
				return line["repo"] == parityRepo && line["number"] == float64(number) && strings.Contains(text, "500")
			})
			return found
		})
	}
}
