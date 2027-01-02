package api

import (
	"context"
	"fmt"
	"log/slog"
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

func cutShort(t *testing.T, handler http.Handler, request *http.Request, held <-chan string, fake *commitPullsFake, want int) int {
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
	testwait.Receive(t, "the read cut short to return", done)
	return sent
}

func cutShortIssue(t *testing.T, handler http.Handler, served *server, project string) (string, []string, []string) {
	t.Helper()
	issue := issueInRepository(t, handler, project, parityRepo, "A read its caller leaves")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", parityBeforeMergeCheck)
	commits, ids := latencyResults(t, handler, issue.Key, "k1", cutShortCommits)
	awaitBackgroundWrites(t, served)
	return issue.Key, commits, ids
}

func TestAResultsReadAsksGitHubNothingOnceItsCallerHasGone(t *testing.T) {
	t.Parallel()
	handler, _, served, fake := readThroughGitHub(t, parityRepo)
	served.resultsCallSlots = resultsReadConcurrency
	standingResultsClock(served)
	issue, _, _ := cutShortIssue(t, handler, served, "GONE")
	github := newCutShortGitHub(t, issue, 0)
	fake.answers(github.answer(t.Context()))
	request := newDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice")
	sent := cutShort(t, handler, request, github.held, fake, resultsReadConcurrency)
	github.releaseAll()
	awaitBackgroundWrites(t, served)
	if late := fake.sent() - sent; late != 0 {
		t.Errorf("Dispatch sent GitHub %d requests after the read's caller had gone, want none", late)
	}
}

// If this test fails because it is brittle, delete it.
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // the second read measures the daemon's ten-second HTTP client deadline (deadlineResults).
func TestAReadCutShortKeepsWhatItFetchedForEveryProcess(t *testing.T) {
	standIn := newReadThroughStandIn(t, parityRepo)
	first, database, firstServed := standIn.process(t, nil)
	firstServed.resultsCallSlots = resultsReadConcurrency
	clock := standingResultsClock(firstServed)
	issue, commits, ids := cutShortIssue(t, first, firstServed, "CUT")
	github := newCutShortGitHub(t, issue, resultsReadConcurrency)
	standIn.fake.answers(github.answer(t.Context()))
	request := newDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice")
	sent := cutShort(t, first, request, github.held, standIn.fake, resultsReadConcurrency)
	github.releaseAll()
	awaitBackgroundWrites(t, firstServed)
	if late := standIn.fake.sent() - sent; late != 0 {
		t.Errorf("Dispatch sent GitHub %d requests after the read's caller had gone, want none", late)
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
		t.Fatal("the cut read did not store pull request 97's attributed head")
	}
	kept := github.answeredAtOnce()
	if len(kept) != resultsReadConcurrency {
		t.Fatalf("GitHub answered %d commits before the cut, want %d", len(kept), resultsReadConcurrency)
	}
	github.askedFrom()

	second, _, secondServed := standIn.process(t, database)
	secondServed.resultsClock = clock.Now
	read := deadlineResults(t, second, issue, "the second process's read")
	asked := github.askedFrom()
	for _, sha := range commits {
		want := 1
		if slices.Contains(kept, sha) {
			want = 0
		}
		if asked[sha] != want {
			t.Errorf("the second process asked GitHub about %s %d times, want %d (kept before the cut: %t)", sha, asked[sha], want, want == 0)
		}
	}
	assertLatencyResults(t, read, "k1", ids, model.CommitOtherCommit)
	if got := parityBases(checkOf(t, read, "k1")); !slices.Equal(got, []string{fmt.Sprintf("pull request 97 at %.7s", newHeadCommit)}) {
		t.Errorf("the second process compared k1 with %v, want pull request 97's head", got)
	}
}

func TestAReadOnlyReadCutShortKeepsNothing(t *testing.T) {
	t.Parallel()
	standIn := newReadThroughStandIn(t, parityRepo)
	pair := newParityIdentity(t, standIn.pem)
	rig := newBrokerTokenRigOn(t, testServerOptions{
		app:           &auth.AppConfig{ClientID: "Iv1.test", PEM: standIn.pem},
		githubAPIBase: standIn.upstream,
	})
	rig.broker.Says(parityWriterToken, pair.writing)
	rig.broker.Says(parityReadOnlyToken, pair.narrowed)
	standingResultsClock(rig.served)
	rig.served.resultsCallSlots = resultsReadConcurrency
	issue, _, _ := cutShortIssue(t, rig.handler, rig.served, "NARROW")
	github := newCutShortGitHub(t, issue, resultsReadConcurrency)
	standIn.fake.answers(github.answer(t.Context()))
	found := parityStored(t, rig.database)
	request := pair.caller.presenting(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", parityReadOnlyToken, nil)
	cutShort(t, rig.handler, request, github.held, standIn.fake, resultsReadConcurrency)
	github.releaseAll()
	awaitBackgroundWrites(t, rig.served)
	if left := parityStored(t, rig.database); left != found {
		t.Errorf("the read-only read cut short changed the stored rows; it found\n%s\nand left\n%s", found, left)
	}
}

func TestAFetchTheCutInterruptedIsNotKept(t *testing.T) {
	t.Parallel()
	handler, database, served, fake := readThroughGitHub(t, parityRepo)
	clock := standingResultsClock(served)
	issue, commits, _ := cutShortIssue(t, handler, served, "MID")
	fake.answers(func(_, sha string) string { return "[" + parityOpenPullTitled(97, sha, "Tidy the build") + "]" })
	holds := newCutShortHolds(t)
	fake.listsCommits(func(_, number string) string {
		holds.hold(t.Context(), number)
		return `[]`
	})
	found := parityStored(t, database)
	request := newDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice")
	cutShort(t, handler, request, holds.held, fake, 1)
	holds.releaseAll()
	awaitBackgroundWrites(t, served)
	if left := parityStored(t, database); left != found {
		t.Errorf("the read cut short kept a fetch the cut interrupted; it found\n%s\nand left\n%s", found, left)
	}
	for _, sha := range commits {
		if hold := served.commitPulls.Held(parityRepo, sha, clock.Now()); hold != delivery.CommitPullUnheld {
			t.Errorf("the read cut short left %s held %v, want unheld", sha, hold)
		}
	}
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
	holds := newCutShortHolds(t)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served.resultsPrefetched = func() { holds.hold(r.Context(), "the completed prefetch") }
		first.ServeHTTP(w, r)
	})
	request := newDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice")
	cutShort(t, handler, request, holds.held, standIn.fake, 1)
	served.resultsPrefetched = nil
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
		served.commitPulls.Fail(repo, sha, again, delivery.EarlierRead{})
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

func TestAHistoryAnswerPastTheGitHubDeadlineLeavesTheFullAnswerEligible(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Now().UTC().Truncate(time.Second))
	rig, head := newDiscoveryIssue(t, fixtureAppPEM(t), false, func(options *testServerOptions) {
		options.clock = clock
	})
	rig.recordUnheaded(t)
	rig.namesUnattributedPull()
	history := messagesKey(parityRepo, 62)
	rig.github.answer(history, discoveryAnswered(fmt.Sprintf(
		`[{"sha":%q,"commit":{"message":%q}}]`, unheadedCommit, rig.issue+": the work")))
	arrived, release := make(chan struct{}), make(chan struct{})
	open := sync.OnceFunc(func() { close(release) })
	defer open()
	var first sync.Once
	rig.github.holds(func(_ http.ResponseWriter, r *http.Request, key string) bool {
		held := false
		if key == history {
			first.Do(func() { held = true; close(arrived) })
		}
		if !held {
			return false
		}
		select {
		case <-release:
			return false
		case <-r.Context().Done():
			return true
		case <-t.Context().Done():
			return true
		}
	})
	response := rig.start(t, t.Context(), discoveryWriter)
	testwait.Receive(t, "the history read to reach GitHub", arrived)
	clock.Advance(40 * time.Second)
	open()
	read := rig.finish(t, testwait.Receive(t, "the results read at its GitHub deadline", response),
		discoveryWriter, "the read whose history answer arrived after its deadline")
	notKnown(t, rig, read, head)
	if held := rig.served.commitPulls.Held(parityRepo, unheadedCommit, rig.clock.now()); held != delivery.CommitPullUnheld {
		t.Errorf("the deadline-cut history left its commit held %v, want unheld", held)
	}
	answered, err := delivery.AnsweredCommitPulls(t.Context(), rig.stack.rig.database.Pool,
		[]string{unheadedCommit}, rig.clock.now())
	if err != nil {
		t.Fatal(err)
	}
	if len(answered) != 0 {
		t.Errorf("the deadline-cut history left durable answered records %v, want none", answered)
	}
	rig.github.holds(nil)
	healthy, asked := rig.read(t, discoveryWriter, "the healthy read immediately after the deadline cut")
	wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
	wantAsked(t, asked, history, 1)
	headIsASubject(t, rig, healthy, head)
}

func TestAReadTheDeadlineCutStoresNothingThatKeepsTheNextReadFromAPullRequestItCouldNotRead(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Now().UTC().Truncate(time.Second))
	rig, head := newDiscoveryIssue(t, fixtureAppPEM(t), false, func(options *testServerOptions) {
		options.clock = clock
	})
	rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	pulls := pullsKey(parityRepo, unheadedCommit)
	rig.github.answer(pulls, discoveryAnswered(pullsAtAndPastTheCommit(rig.issue)))
	history := messagesKey(parityRepo, 62)
	rig.github.answer(history, pullRequest62History(rig.issue))
	reading := holdFirstAskUntilItEnds(t, rig, history)
	response := rig.start(t, t.Context(), discoveryWriter)
	testwait.Receive(t, "the read of pull request 62's commits to reach GitHub", reading)
	clock.Advance(resultsGitHubTimeout)
	cut := rig.finish(t, testwait.Receive(t, "the read cut at its GitHub deadline", response), discoveryWriter,
		"the read whose deadline cut its read of pull request 62's commits")
	at61, at62 := fmt.Sprintf("pull request 61 at %.7s", unheadedCommit), fmt.Sprintf("pull request 62 at %.7s", pastHeadCommit)
	rig.wantStands(t, cut, "k1", passAtUnheaded, model.CommitAtBasis+" "+at61)
	wantPass(t, cut, "k1", notKnownPass, head+": yes", at61+": yes")
	if stored := headRowsOf(t, rig, 61, 62); stored != 0 {
		t.Errorf("the cut read stored %d rows of pull requests 61 and 62, want none", stored)
	}
	wantClaim(t, rig, delivery.CommitPullUnheld, "a read the deadline cut releases its claim")
	healthy, asked := rig.read(t, discoveryWriter, "the healthy read after the cut")
	wantAsked(t, asked, pulls, 1)
	wantAsked(t, asked, history, 1)
	rig.wantStands(t, healthy, "k1", passAtUnheaded, model.CommitAtBasis+" "+at61)
	wantPass(t, healthy, "k1", model.PassStandsNo, head+": yes", at61+": yes", at62+": no (no_result)")
}

type stoppedRetryWaits struct {
	waiting chan struct{}
	once    sync.Once
}

func (w *stoppedRetryWaits) Sleep(ctx context.Context, _ time.Duration) error {
	w.once.Do(func() { close(w.waiting) })
	<-ctx.Done()
	return ctx.Err()
}

func TestAGitHubDeadlineThatEndsAWaitToTryAgainCutsTheRead(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Now().UTC().Truncate(time.Second))
	waits := &stoppedRetryWaits{waiting: make(chan struct{})}
	rig, head := newDiscoveryIssue(t, fixtureAppPEM(t), false, func(options *testServerOptions) {
		options.clock = clock
		options.pageWaits = waits
	})
	rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	pulls := pullsKey(parityRepo, unheadedCommit)
	rig.github.answer(pulls, discoveryBadGateway)
	response := rig.start(t, t.Context(), discoveryWriter)
	testwait.Receive(t, "the read to wait to ask GitHub for the commit's pull requests again after a 502", waits.waiting)
	clock.Advance(resultsGitHubTimeout)
	cut := rig.finish(t, testwait.Receive(t, "the read cut at its GitHub deadline", response), discoveryWriter,
		"the read whose deadline ended its wait to try again")
	rig.wantStands(t, cut, "k1", passAtUnheaded, notKnownResult)
	wantClaim(t, rig, delivery.CommitPullUnheld, "a read the deadline cut in its wait to try again releases its claim")
	wantNoAnsweredRecord(t, rig)
	rig.github.answer(pulls, discoveryAnswered(parityOpenPull(61, unheadedCommit, rig.issue)))
	healthy, asked := rig.read(t, discoveryWriter, "the healthy read after the cut")
	wantAsked(t, asked, pulls, 1)
	wantLearnedHead(t, rig, healthy, head)
}

func TestADeadlineCutBesideAnotherFailureEndsTheClaimByTheFailureTheReadRestsOn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                    string
		failingFirst, cutSecond string
		want                    delivery.CommitPullHold
		asks                    int
	}{
		{
			name:         "the deadline cuts the commits of the open pull request the read rests on while a closed one's answer 502, so the claim is released",
			failingFirst: parityClosedPullTitled(63, unheadedCommit, "Tidy the build"),
			cutSecond:    parityOpenPullTitled(62, pastHeadCommit, "Tidy the build"),
			want:         delivery.CommitPullUnheld, asks: 1,
		},
		{
			name:         "the commits of the open pull request the read rests on answer 502 while the deadline cuts a closed one's, so the claim fails",
			failingFirst: parityOpenPullTitled(62, pastHeadCommit, "Tidy the build"),
			cutSecond:    parityClosedPullTitled(63, unheadedCommit, "Tidy the build"),
			want:         delivery.CommitPullFailed, asks: 0,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			clock := clocktest.New(time.Now().UTC().Truncate(time.Second))
			rig, _ := newDiscoveryIssue(t, fixtureAppPEM(t), false, func(options *testServerOptions) {
				options.clock = clock
			})
			rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
			pulls := pullsKey(parityRepo, unheadedCommit)
			rig.github.answer(pulls, discoveryAnswered("["+row.failingFirst+","+row.cutSecond+"]"))
			failing, cutting := messagesKey(parityRepo, 63), messagesKey(parityRepo, 62)
			if row.want == delivery.CommitPullFailed {
				failing, cutting = cutting, failing
			}
			rig.github.answer(failing, discoveryBadGateway)
			reading := holdFirstAskUntilItEnds(t, rig, cutting)
			response := rig.start(t, t.Context(), discoveryWriter)
			testwait.Receive(t, "the read of the second pull request's commits to reach GitHub", reading)
			clock.Advance(resultsGitHubTimeout)
			cut := rig.finish(t, testwait.Receive(t, "the read cut at its GitHub deadline", response), discoveryWriter,
				"the read whose deadline cut one pull request's commits beside another's 502")
			rig.wantStands(t, cut, "k1", passAtUnheaded, notKnownResult)
			if stored := headRowsOf(t, rig, 62, 63); stored != 0 {
				t.Errorf("the cut read stored %d rows of pull requests 62 and 63, want none", stored)
			}
			wantClaim(t, rig, row.want, "the failure of the open pull request's commits decides the claim")
			_, asked := rig.read(t, discoveryWriter, "a later read in the process")
			wantAsked(t, asked, pulls, row.asks)
		})
	}
}

func TestARecordedResultsReadThroughEndsAtItsGitHubDeadline(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Now().UTC().Truncate(time.Second))
	rig, _ := newDiscoveryIssue(t, fixtureAppPEM(t), false, func(options *testServerOptions) {
		options.clock = clock
	})
	reading := holdFirstAskUntilItEnds(t, rig, pullsKey(parityRepo, unheadedCommit))
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+rig.issue+"/results", resultBody("k1", "pass", unheadedCommit, nil), "alice")
	recorded := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		rig.stack.rig.handler.ServeHTTP(response, request)
		recorded <- response
	}()
	testwait.Receive(t, "the record's read-through to ask GitHub for the commit's pull requests", reading)
	deadline := clock.Now().Add(resultsGitHubTimeout)
	if !slices.ContainsFunc(clock.Armed(), deadline.Equal) {
		t.Fatalf("the record's read-through asks GitHub under no deadline at %s; the clock holds %v", deadline, clock.Armed())
	}
	clock.Advance(resultsGitHubTimeout)
	if response := testwait.Receive(t, "the record to answer once its read-through's GitHub deadline passed", recorded); response.Code != http.StatusCreated {
		t.Fatalf("record at %s: status=%d body=%s", unheadedCommit, response.Code, response.Body.String())
	}
}

func TestARecordedResultsReadThroughTheDeadlineCutStoresNothing(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Now().UTC().Truncate(time.Second))
	rig, head := newDiscoveryIssue(t, fixtureAppPEM(t), false, func(options *testServerOptions) {
		options.clock = clock
	})
	pulls := pullsKey(parityRepo, unheadedCommit)
	rig.github.answer(pulls, discoveryAnswered(pullsAtAndPastTheCommit(rig.issue)))
	history := messagesKey(parityRepo, 62)
	rig.github.answer(history, pullRequest62History(rig.issue))
	reading := holdFirstAskUntilItEnds(t, rig, history)
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+rig.issue+"/results", resultBody("k1", "pass", unheadedCommit, nil), "alice")
	recorded := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		rig.stack.rig.handler.ServeHTTP(response, request)
		recorded <- response
	}()
	testwait.Receive(t, "the record's read-through of pull request 62's commits to reach GitHub", reading)
	clock.Advance(resultsGitHubTimeout)
	response := testwait.Receive(t, "the record to answer once its read-through's GitHub deadline passed", recorded)
	if response.Code != http.StatusCreated {
		t.Fatalf("record at %s: status=%d body=%s", unheadedCommit, response.Code, response.Body.String())
	}
	id := decodeBody[recordedResult](t, response).Result.ID
	rig.ids[passAtUnheaded], rig.names[id] = id, passAtUnheaded
	if stored := headRowsOf(t, rig, 61, 62); stored != 0 {
		t.Errorf("the cut read-through stored %d rows of pull requests 61 and 62, want none", stored)
	}
	healthy, asked := rig.read(t, discoveryWriter, "the healthy read after the cut read-through")
	wantAsked(t, asked, pulls, 1)
	wantAsked(t, asked, history, 1)
	at61, at62 := fmt.Sprintf("pull request 61 at %.7s", unheadedCommit), fmt.Sprintf("pull request 62 at %.7s", pastHeadCommit)
	rig.wantStands(t, healthy, "k1", passAtUnheaded, model.CommitAtBasis+" "+at61)
	wantPass(t, healthy, "k1", model.PassStandsNo, head+": yes", at61+": yes", at62+": no (no_result)")
}

const secondPastHeadCommit = "c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7"

func TestAFailedClaimNamesTheFailureThatFailedItNotTheDeadlinesCut(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Now().UTC().Truncate(time.Second))
	logged := &logtest.Buffer{}
	rig, _ := newDiscoveryIssue(t, fixtureAppPEM(t), false, func(options *testServerOptions) {
		options.clock = clock
		options.logger = slog.New(slog.NewJSONHandler(logged, nil))
	})
	rig.recordUnheaded(t)
	pulls := pullsKey(parityRepo, unheadedCommit)
	sixtyThree := parityOpenPullTitled(63, secondPastHeadCommit, "Tidy the build")
	rig.github.answer(pulls, discoveryAnswered("["+parityOpenPullTitled(62, pastHeadCommit, "Tidy the build")+","+sixtyThree+"]"))
	rig.github.answer(pullsKey(parityRepo, secondUnheadedCommit), discoveryAnswered("["+sixtyThree+"]"))
	rig.github.answer(messagesKey(parityRepo, 63), discoveryBadGateway)
	reading := holdFirstAskUntilItEnds(t, rig, messagesKey(parityRepo, 62))
	response := rig.start(t, t.Context(), discoveryWriter)
	testwait.Receive(t, "the read of pull request 62's commits to reach GitHub", reading)
	second := rig.served.commitPullFlights.find(flightKeyOf(parityRepo, secondUnheadedCommit))
	if second == nil {
		t.Fatal("the read registered no fetch of the second commit's pull requests")
	}
	testwait.Receive(t, "the second commit's fetch, whose read of pull request 63's commits answers 502, to land", second.done)
	clock.Advance(resultsGitHubTimeout)
	rig.finish(t, testwait.Receive(t, "the read cut at its GitHub deadline", response), discoveryWriter,
		"the read whose deadline cut pull request 62's commits beside pull request 63's 502")
	wantClaim(t, rig, delivery.CommitPullFailed, "pull request 63's 502, which the deadline did not cause, fails the read")
	_, asked := rig.read(t, discoveryWriter, "a later read the failed claim refuses")
	wantAsked(t, asked, pulls, 0)
	lines := commitPullsCauseLines(t, logged)
	if len(lines) != 1 {
		t.Fatalf("the reads wrote %d lines naming the read of %s, want the refused read's one: %v", len(lines), pulls, lines)
	}
	if text, _ := lines[0]["earlier_error"].(string); !strings.Contains(text, "PR #63") || strings.Contains(text, errResultsGitHubDeadline.Error()) {
		t.Errorf("the refused read's line names the earlier error %q, want pull request 63's 502 that failed the claim, not the deadline's cut of pull request 62", text)
	}
}

func TestADeadlineCutOfTheCommitsPullsReadBesideAHistory502FailsTheClaim(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Now().UTC().Truncate(time.Second))
	rig, _ := newDiscoveryIssue(t, fixtureAppPEM(t), false, func(options *testServerOptions) {
		options.clock = clock
	})
	rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	pulls := pullsKey(parityRepo, unheadedCommit)
	parentPull := strings.TrimSuffix(strings.TrimPrefix(parityParentPull(64, secondPastHeadCommit, rig.issue), "["), "]")
	rig.github.answer(pulls, discoveryAnswered("["+parityOpenPullTitled(62, pastHeadCommit, "Tidy the build")+","+parentPull+"]"))
	rig.github.answer(messagesKey(parityRepo, 62), discoveryBadGateway)
	repository := parityRepository + " of " + parityRepo
	pullsAsked, arrived := make(chan struct{}), make(chan struct{})
	var askedOnce, heldOnce sync.Once
	rig.github.holds(func(_ http.ResponseWriter, r *http.Request, key string) bool {
		if key == pulls {
			askedOnce.Do(func() { close(pullsAsked) })
			return false
		}
		held := false
		select {
		case <-pullsAsked:
			if key == repository {
				heldOnce.Do(func() { held = true; close(arrived) })
			}
		default:
		}
		if !held {
			return false
		}
		select {
		case <-r.Context().Done():
		case <-t.Context().Done():
		}
		return true
	})
	response := rig.start(t, t.Context(), discoveryWriter)
	testwait.Receive(t, "the read of the repository's parent for pull request 64 to reach GitHub", arrived)
	clock.Advance(resultsGitHubTimeout)
	cut := rig.finish(t, testwait.Receive(t, "the read cut at its GitHub deadline", response), discoveryWriter,
		"the read whose deadline cut its read of the commit's pull requests after pull request 62's 502")
	rig.wantStands(t, cut, "k1", passAtUnheaded, notKnownResult)
	if stored := headRowsOf(t, rig, 62, 64); stored != 0 {
		t.Errorf("the cut read stored %d rows of pull requests 62 and 64, want none", stored)
	}
	wantClaim(t, rig, delivery.CommitPullFailed, "pull request 62's 502, which the deadline did not cause, fails the read")
	_, asked := rig.read(t, discoveryWriter, "a later read in the process")
	wantAsked(t, asked, pulls, 0)
}

func TestADeadlineCutOfOnlyAClosedPullRequestsHistoryLeavesTheAnswerStanding(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Now().UTC().Truncate(time.Second))
	rig, head := newDiscoveryIssue(t, fixtureAppPEM(t), false, func(options *testServerOptions) {
		options.clock = clock
	})
	rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryAnswered("["+parityOpenPullTitled(61, unheadedCommit, rig.issue+" the work")+","+
		parityClosedPullTitled(63, unheadedCommit, "Tidy the build")+"]"))
	reading := holdFirstAskUntilItEnds(t, rig, messagesKey(parityRepo, 63))
	response := rig.start(t, t.Context(), discoveryWriter)
	testwait.Receive(t, "the read of the closed pull request 63's commits to reach GitHub", reading)
	clock.Advance(resultsGitHubTimeout)
	read := rig.finish(t, testwait.Receive(t, "the read cut at its GitHub deadline", response), discoveryWriter,
		"the read whose deadline cut only the closed pull request's commits")
	wantLearnedHead(t, rig, read, head)
	if stored := headRowsOf(t, rig, 61, 63); stored != 0 {
		t.Errorf("the cut read stored %d rows of pull requests 61 and 63, want none", stored)
	}
	wantClaim(t, rig, delivery.CommitPullUnheld, "a read the deadline cut releases its claim")
}

func pullsAtAndPastTheCommit(issue string) string {
	return "[" + parityOpenPullTitled(61, unheadedCommit, issue+" the work") + "," + parityOpenPullTitled(62, pastHeadCommit, "Tidy the build") + "]"
}

func pullRequest62History(issue string) discoveryAnswer {
	return discoveryAnswered(fmt.Sprintf(`[{"sha":%q,"commit":{"message":%q}},{"sha":%q,"commit":{"message":"Tidy the build"}}]`,
		unheadedCommit, issue+": the work", pastHeadCommit))
}

func holdFirstAskUntilItEnds(t *testing.T, rig *discoveryRig, key string) <-chan struct{} {
	t.Helper()
	arrived := make(chan struct{})
	var first sync.Once
	rig.github.holds(func(_ http.ResponseWriter, r *http.Request, asked string) bool {
		held := false
		if asked == key {
			first.Do(func() { held = true; close(arrived) })
		}
		if !held {
			return false
		}
		select {
		case <-r.Context().Done():
		case <-t.Context().Done():
		}
		return true
	})
	return arrived
}

func parityClosedPullTitled(number int, head, title string) string {
	return fmt.Sprintf(`{"number":%d,"title":%q,"body":"","html_url":"https://github.com/%s/pull/%d",
		"state":"closed","merged":false,"updated_at":%q,
		"head":{"ref":"legion/x","sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main"}}`,
		number, title, parityRepo, number, parityPullUpdatedAt, head, parityRepo)
}

func wantClaim(t *testing.T, rig *discoveryRig, want delivery.CommitPullHold, why string) {
	t.Helper()
	if held := rig.served.commitPulls.Held(parityRepo, unheadedCommit, rig.clock.now()); held != want {
		t.Errorf("the cut read left the commit's claim %v, want %v: %s", held, want, why)
	}
}

func wantNoAnsweredRecord(t *testing.T, rig *discoveryRig) {
	t.Helper()
	answered, err := delivery.AnsweredCommitPulls(t.Context(), rig.stack.rig.database.Pool, []string{unheadedCommit}, rig.clock.now())
	if err != nil {
		t.Fatal(err)
	}
	if len(answered) != 0 {
		t.Errorf("the cut read left answered records %v for every process, want none", answered)
	}
}

func headRowsOf(t *testing.T, rig *discoveryRig, numbers ...int) int {
	t.Helper()
	var count int
	if err := rig.stack.rig.database.Pool.QueryRow(t.Context(),
		`select count(*) from pull_request_heads where repo = $1 and number = any($2)`, parityRepo, numbers).Scan(&count); err != nil {
		t.Fatalf("count the rows of pull requests %v: %v", numbers, err)
	}
	return count
}
