package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The results read of an issue whose results sit at many commits no stored head names can need
// longer than its caller waits: INFRA's daemon gives GET /api/v1/issues/INFRA-4333/results, with
// 210 such commits, ten seconds, and asks again about every 74 seconds while the read never ends
// in time (dispatch://INFRA-3663). These tests hold what a read cut short by its caller does: it
// asks GitHub nothing more, and it keeps, for every process on the database, each answer GitHub
// gave it before the cut, so the next ask, on any process, asks GitHub for the rest alone. The
// daemon's ten seconds are an event here: the caller leaves once the read's fetches have reached
// GitHub, so arrival order, not a wall clock, decides what was in hand.

// cutShortCommits is how many results each test records, each at a commit of its own that no
// stored head names: more than one read's worth of side-by-side fetches (resultsReadConcurrency)
// beyond the answers a test lets through.
const cutShortCommits = 17

// cutShortGitHub answers the pull requests of each commit a read asks about: the first free commits
// at once and every later one only once the test releases them (releaseAll), so a read can be cut
// short holding exactly free answers. Each answer names one open pull request of the issue, 97,
// whose head is another commit (newHeadCommit), which a writer's read stores and settles. It
// counts each commit asked.
type cutShortGitHub struct {
	mu       sync.Mutex
	issue    string
	free     int
	answered []string
	asked    map[string]int
	held     chan string
	release  chan struct{}
	open     func()
}

func newCutShortGitHub(t *testing.T, issue string, free int) *cutShortGitHub {
	t.Helper()
	g := &cutShortGitHub{issue: issue, free: free, asked: map[string]int{}, held: make(chan string, 4*cutShortCommits), release: make(chan struct{})}
	g.open = sync.OnceFunc(func() { close(g.release) })
	testcleanup.Add(t, g.open)
	return g
}

// answer is the commit-pulls answer of commitPullsFake.answers. A held ask waits for releaseAll or
// for the test's end.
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
			g.held <- sha
			select {
			case <-g.release:
			case <-ctx.Done():
			}
		}
		return openPullAt(97, g.issue)(repo, newHeadCommit)
	}
}

// releaseAll answers every held ask, and every later ask at once.
func (g *cutShortGitHub) releaseAll() { g.open() }

// answeredAtOnce is each commit answered before any was held, in the order GitHub answered them.
func (g *cutShortGitHub) answeredAtOnce() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.answered)
}

// askedFrom is how often each commit has been asked about, and clears the counts.
func (g *cutShortGitHub) askedFrom() map[string]int {
	g.mu.Lock()
	defer g.mu.Unlock()
	asked := g.asked
	g.asked = map[string]int{}
	return asked
}

// cutShort starts request on handler, waits for want of its fetches to be held at GitHub, ends the
// request's context, waits for the handler to return, and answers what GitHub had been sent at
// the moment of the cut (sent) and the response.
func cutShort(t *testing.T, handler http.Handler, request *http.Request, github *cutShortGitHub, fake *commitPullsFake, want int) (int, *httptest.ResponseRecorder) {
	t.Helper()
	ctx, cancel := context.WithCancel(request.Context())
	defer cancel()
	request = request.WithContext(ctx)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { answer := httptest.NewRecorder(); handler.ServeHTTP(answer, request); done <- answer }()
	for range want {
		testwait.Receive(t, "the read's fetches to be held at GitHub", github.held)
	}
	sent := fake.sent()
	cancel()
	response := testwait.Receive(t, "the read cut short to return", done)
	return sent, response
}

// cutShortIssue makes an issue of project in parityRepo on handler whose one before_merge check
// holds cutShortCommits results, each at a commit of its own, and answers the issue's key, the
// commits and the results' ids.
func cutShortIssue(t *testing.T, handler http.Handler, served *server, project string) (string, []string, []string) {
	t.Helper()
	issue := issueInRepository(t, handler, project, parityRepo, "A read its caller leaves")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", parityBeforeMergeCheck)
	commits, ids := latencyResults(t, handler, issue.Key, "k1", cutShortCommits)
	awaitBackgroundWrites(t, served)
	return issue.Key, commits, ids
}

// A read whose caller leaves while GitHub answers slowly sends GitHub nothing after the cut: the
// fetches in flight end with the request, and no further fetch, CI read or other call starts,
// in the handler or in any work it leaves running.
func TestAResultsReadAsksGitHubNothingOnceItsCallerHasGone(t *testing.T) {
	t.Parallel()
	handler, _, served, fake := readThroughGitHub(t, parityRepo)
	standingResultsClock(served)
	issue, _, _ := cutShortIssue(t, handler, served, "GONE")
	github := newCutShortGitHub(t, issue, 0)
	fake.answers(github.answer(t.Context()))
	request := newDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice")
	sent, _ := cutShort(t, handler, request, github, fake, resultsReadConcurrency)
	github.releaseAll()
	awaitBackgroundWrites(t, served)
	if late := fake.sent() - sent; late != 0 {
		t.Errorf("Dispatch sent GitHub %d requests after the read's caller had gone, want none", late)
	}
}

// A writer's read cut short after GitHub answered eight of its commits keeps those eight answers
// where every process reads them: a second process on the same database, whose own claims start
// empty as another pod's do, asks GitHub nothing about those commits, asks about each other commit
// once, and finishes inside the daemon's ten-second bound. The kept answer is the stored pull
// request too: the second process compares the check with pull request 97's head, which only the
// first process's answers named.
func TestAReadCutShortKeepsWhatItFetchedForEveryProcess(t *testing.T) {
	// Not parallel: the second read measures the daemon's ten-second HTTP client deadline
	// (deadlineResults).
	standIn := newReadThroughStandIn(t, parityRepo)
	first, database, firstServed := standIn.process(t, nil)
	clock := standingResultsClock(firstServed)
	issue, commits, ids := cutShortIssue(t, first, firstServed, "CUT")
	github := newCutShortGitHub(t, issue, resultsReadConcurrency)
	standIn.fake.answers(github.answer(t.Context()))
	request := newDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice")
	cutShort(t, first, request, github, standIn.fake, resultsReadConcurrency)
	github.releaseAll()
	awaitBackgroundWrites(t, firstServed)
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

// A read-only caller's read cut short keeps nothing: it stores no answer, no answered read and no
// claim, before the cut or after it (plan D32), so a later read asks GitHub as before.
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
	issue, _, _ := cutShortIssue(t, rig.handler, rig.served, "NARROW")
	github := newCutShortGitHub(t, issue, resultsReadConcurrency)
	standIn.fake.answers(github.answer(t.Context()))
	found := parityStored(t, rig.database)
	foundInProcess := fmt.Sprintf("%+v", &rig.served.commitPulls)
	request := pair.caller.presenting(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", parityReadOnlyToken, nil)
	cutShort(t, rig.handler, request, github, standIn.fake, resultsReadConcurrency)
	github.releaseAll()
	awaitBackgroundWrites(t, rig.served)
	if left := parityStored(t, rig.database); left != found {
		t.Errorf("the read-only read cut short changed the stored rows; it found\n%s\nand left\n%s", found, left)
	}
	if left := fmt.Sprintf("%+v", &rig.served.commitPulls); left != foundInProcess {
		t.Errorf("the read-only read cut short changed the claims; it found\n%s\nand left\n%s", foundInProcess, left)
	}
}

// A fetch the cut interrupts is no answer to keep: GitHub named the commit's pull request, but the
// read of that pull request's commit messages, which its attribution needs, was still under way
// when the caller left. The read stores no head and no answered read and leaves no claim, so the
// next read asks GitHub about the commit again rather than taking the cut for GitHub's answer.
func TestAFetchTheCutInterruptedIsNotKept(t *testing.T) {
	t.Parallel()
	handler, database, served, fake := readThroughGitHub(t, parityRepo)
	clock := standingResultsClock(served)
	issue, commits, _ := cutShortIssue(t, handler, served, "MID")
	fake.answers(openPullAt(97, issue))
	held := make(chan string, 4*cutShortCommits)
	release := make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	testcleanup.Add(t, free)
	fake.listsCommits(func(_, number string) string {
		held <- number
		select {
		case <-release:
		case <-t.Context().Done():
		}
		return `[]`
	})
	found := parityStored(t, database)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	request := newDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice").WithContext(ctx)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { answer := httptest.NewRecorder(); handler.ServeHTTP(answer, request); done <- answer }()
	testwait.Receive(t, "a fetch's read of the pull request's commit messages to be held", held)
	cancel()
	testwait.Receive(t, "the read cut short to return", done)
	free()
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
