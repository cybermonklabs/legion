package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

func cutShortIssue(t *testing.T, handler http.Handler, served *server, project string) (string, []string, []string) {
	t.Helper()
	issue := issueInRepository(t, handler, project, parityRepo, "A read its caller leaves")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", parityBeforeMergeCheck)
	commits, ids := latencyResults(t, handler, issue.Key, "k1", cutShortCommits)
	awaitBackgroundWrites(t, served)
	return issue.Key, commits, ids
}

func TestACutReadStartsNoFetchOrOtherCallOnceItsCallerHasGone(t *testing.T) {
	t.Parallel()
	standIn := newReadThroughStandIn(t, parityRepo)
	clock := clocktest.New(historyClockStart)
	handler, _, served := standIn.process(t, nil, onTheClock(clock, resultsReadConcurrency))
	standingResultsClock(served)
	issue, _, _ := cutShortIssue(t, handler, served, "GONE")
	github := newCutShortGitHub(t, issue, 0)
	standIn.fake.answers(github.answer(t.Context()))
	request := newDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice")
	sent := cutShort(t, handler, request, github.held, standIn.fake, resultsReadConcurrency, func() { passTheDeadline(t, clock) })
	github.releaseAll()
	awaitBackgroundWrites(t, served)
	if late := standIn.fake.sent() - sent; late != 0 {
		t.Errorf("Dispatch sent GitHub %d requests after the read's caller had gone, want none", late)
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
