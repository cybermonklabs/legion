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

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// cutShortCommits is how many results each test records, each at a commit of its own that no
// stored head names: more than one read's worth of side-by-side fetches beyond the answers a test
// lets through, for a read held to resultsReadConcurrency calls (server.resultsCallSlots), as each
// test that cuts a read after that many asks holds it.
const cutShortCommits = 17

// cutShortHolds is the asks a GitHub stand-in holds: each is announced on held, by its commit or
// pull request, and answered once the test releases them all (releaseAll) or the test ends.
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

// hold announces id and waits for releaseAll or for ctx's end.
func (h *cutShortHolds) hold(ctx context.Context, id string) {
	h.held <- id
	select {
	case <-h.release:
	case <-ctx.Done():
	}
}

// releaseAll answers every held ask, and every later ask at once.
func (h *cutShortHolds) releaseAll() { h.open() }

// cutShortGitHub answers the pull requests of each commit a read asks about: the first free commits
// at once and every later one only once the test releases them (releaseAll), so a read can be cut
// short holding exactly free answers. Each answer names one open pull request of the issue, 97,
// whose head is another commit (newHeadCommit), which a writer's read stores and settles. It
// counts each commit asked.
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
			g.hold(ctx, sha)
		}
		return openPullAt(97, g.issue)(repo, newHeadCommit)
	}
}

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

// cutShort starts request on handler, waits for want of its asks to be held at GitHub (held), ends
// the request's context, runs end where it is not nil, waits for the handler to return, and answers
// what GitHub had been sent at the moment of the cut (sent). A writer's read returns only once its
// fetches in flight at the cut have ended, so end releases what GitHub holds or passes the read's
// GitHub deadline (passTheDeadline).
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

// passTheDeadline moves clock, the clock of a process on onTheClock's options that has not moved
// from historyClockStart, to the GitHub deadline of the results read it serves, once the read has
// armed it.
func passTheDeadline(t *testing.T, clock *clocktest.Fake) {
	t.Helper()
	awaitArmedAt(t, clock, "the results read's GitHub deadline", historyClockStart.Add(testHistoryDeadline))
	clock.Advance(testHistoryDeadline)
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

// A writer's read whose caller leaves while GitHub holds every ask starts no fetch and no other
// call after the cut, in the handler or in any work it leaves running: no read-through of the walk
// and no CI read. Its fetches in flight at the cut run on to its GitHub deadline, where GitHub
// still holds them, so Dispatch sends GitHub nothing more. A read-only caller's fetches end with it
// (TestACutReadStoresTheWholeAnswersThatLandWithinItsDeadline's read-only row).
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

// A writer's read cut short after GitHub answered eight of its commits and while it held eight
// more keeps the sixteen answers, those eight among them that GitHub gives only after the cut and
// before the read's GitHub deadline, where every process reads them, and starts no fetch after the
// cut: a second process on the same database, whose own claims start empty as another pod's do,
// asks GitHub nothing about those sixteen commits, asks about the seventeenth once, and finishes
// inside the daemon's ten-second bound. The cut read stores pull request 97's attributed head
// before the second process starts; the second process compares the check with that head too.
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

// readOnlyCutShortRig is a Dispatch reading the stand-in's GitHub, for a read held to
// resultsReadConcurrency calls, whose read-only caller presents parityReadOnlyToken through pair's
// caller, and the key of an issue of project that cutShortIssue made.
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

// A read-only caller's read cut short keeps nothing: it stores no answer, no answered read and no
// claim, before the cut or after it (plan D32), so a later read asks GitHub as before.
func TestAReadOnlyReadCutShortKeepsNothing(t *testing.T) {
	t.Parallel()
	rig, standIn, pair, issue := readOnlyCutShortRig(t, "NARROW")
	github := newCutShortGitHub(t, issue, resultsReadConcurrency)
	standIn.fake.answers(github.answer(t.Context()))
	found := parityStored(t, rig.database)
	foundInProcess := fmt.Sprintf("%+v", &rig.served.commitPulls)
	request := pair.caller.presenting(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", parityReadOnlyToken, nil)
	cutShort(t, rig.handler, request, github.held, standIn.fake, resultsReadConcurrency, nil)
	github.releaseAll()
	awaitBackgroundWrites(t, rig.served)
	if left := parityStored(t, rig.database); left != found {
		t.Errorf("the read-only read cut short changed the stored rows; it found\n%s\nand left\n%s", found, left)
	}
	if left := fmt.Sprintf("%+v", &rig.served.commitPulls); left != foundInProcess {
		t.Errorf("the read-only read cut short changed the claims; it found\n%s\nand left\n%s", foundInProcess, left)
	}
}

// A fetch the read's GitHub deadline interrupts is no answer to keep: GitHub named the commit's
// pull request, but the read of that pull request's commit messages, which its attribution needs,
// was still under way when the caller left, and GitHub held it past the deadline. The read records
// no answered read for every process, stores no attributed head and leaves no claim, so the next
// read asks GitHub about each commit again rather than taking the cut for GitHub's answer.
func TestAFetchTheReadsDeadlineInterruptedIsNotKept(t *testing.T) {
	t.Parallel()
	standIn := newReadThroughStandIn(t, parityRepo)
	clock := clocktest.New(historyClockStart)
	handler, database, served := standIn.process(t, nil, onTheClock(clock, 0))
	stamps := standingResultsClock(served)
	issue, commits, _ := cutShortIssue(t, handler, served, "MID")
	standIn.fake.answers(openPullAt(97, issue))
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

// cutReadSlots and cutReadCommits are the call slots of the writer's read of
// TestACutReadStoresTheWholeAnswersThatLandWithinItsDeadline and the results it plans, each at a
// commit of its own: more commits than slots, so the read leaves commits unstarted while GitHub
// holds the asks it started.
const (
	cutReadSlots   = 2
	cutReadCommits = 4
)

// cutQuietSpan is how long TestACutReadStoresTheWholeAnswersThatLandWithinItsDeadline watches,
// once the released ask's fetch has landed and freed its call slot, for an ask about a commit the
// cut read had not started.
const cutQuietSpan = 500 * time.Millisecond

// TestACutReadStoresTheWholeAnswersThatLandWithinItsDeadline: a writer's read plans more commits
// than its call slots, GitHub holds the two asks of a commit's pull requests it starts, and its
// caller leaves at 10 s. GitHub then answers the first ask, before the read's GitHub deadline,
// naming pull request 97, whose attribution reads the pull request's history. The read stores that
// answer whole, attributed and with its whole-answer marker (answered_whole_at), and fails no claim
// on its commit, so a second process asks GitHub nothing about it. The deadline cuts the second ask:
// its commit holds no marker and its claim is released, not failed, so the second process asks
// about it again, as about each commit the cut read never started, since no fetch starts once its
// caller has gone: between the landing of the first ask and the deadline, GitHub is asked about no
// commit the read had not started. The fetches run on a context whose own end comes
// keepFetchedBound after the read's GitHub deadline. A read-only caller's read asks GitHub for no
// page once its caller has gone.
func TestACutReadStoresTheWholeAnswersThatLandWithinItsDeadline(t *testing.T) {
	t.Parallel()
	t.Run("a writer's read", func(t *testing.T) {
		t.Parallel()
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
		clock.Advance(testHistoryDeadline - leaving)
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
			t.Errorf("the cut read left %s, whose ask its deadline cut, held %v, want its claim released", cutSHA, held)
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
				t.Errorf("the second process asked GitHub about %s %d times, want %d (landed within the cut read's deadline: %t)", sha, again[sha], want, want == 0)
			}
		}
	})
	t.Run("a read-only caller's read", func(t *testing.T) {
		t.Parallel()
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

// Kept answers follow the walk's order and recheck stored heads as the walk does. The first
// planned answer names the second result's commit as its head; the second answer is an older
// same-second observation of that pull request and is discarded once the first stores its head.
// Each fetch is held from the moment it lands until the cut (server.resultsFetched), so the walk
// applies neither answer and the keep pass has both.
func TestKeptAnswersDiscardAFetchedAnswerAtAHeadTheyAlreadyStored(t *testing.T) {
	t.Parallel()
	standIn := newReadThroughStandIn(t, parityRepo)
	first, database, served := standIn.process(t, nil)
	clock := standingResultsClock(served)
	issue := issueInRepository(t, first, "ORDER", parityRepo, "Kept answers in walk order").Key
	uploadDocument(t, first, "/api/v1/issues/"+issue, "verification.md", parityBeforeMergeCheck)
	commits, _ := latencyResults(t, first, issue, "k1", 2)
	awaitBackgroundWrites(t, served)
	// Results are walked newest first, the reverse of latencyResults' recording order.
	standIn.fake.answers(func(repo, sha string) string {
		head := commits[1]
		if sha == commits[1] {
			head = commits[0]
		}
		return openPullAt(97, issue)(repo, head)
	})
	// GitHub holds 97 at the first answer's head, commits[0], and lists its commits up to it, so
	// the older observation's view of 97 is the one whose history reads short.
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

// A completed empty answer stands for every process until the five-minute claim span ends, at
// which moment a new read asks GitHub again.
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

// A holder that returns after its claim lapsed cannot publish a shared completion over the
// replacement holder's failure, even where its own old answer named a pull request.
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

// Once storing an answer succeeds, cancellation cannot discard the shared completion. A second
// process asks nothing about the pair even when the caller leaves between the store and record.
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

// TestACommitPullsAskCutByTheReadsDeadlineReleasesTheClaim: a writer's read whose own GitHub
// deadline cuts its ask of a result commit's pull requests, the ask itself or the read of the commit
// list of a pull request GitHub names for the commit, headed past it or at it, reads the result not
// known for the deadline's cause, records nothing for other processes and leaves no failed claim, so
// a second read on the same server asks GitHub for the commit at once; so does a read whose store of
// GitHub's answer fails beside the cut. GitHub's own failure, of the ask, 502 at every try, or of the
// commit list of a pull request named past the commit beside a cut one, headed past the commit or at
// it, 500, fails the claim, and the second read asks GitHub nothing about the commit.
func TestACommitPullsAskCutByTheReadsDeadlineReleasesTheClaim(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	pulls := pullsKey(parityRepo, unheadedCommit)
	pastDeadline := causeWant{dependencyHistory, map[string]any{"repo": parityRepo, "number": float64(62)}, githubDeadlineCause}
	for _, row := range []struct {
		name, project string
		// plant makes GitHub answer the first read, and answers the key of the request GitHub holds
		// until the read's deadline cuts it, "" where GitHub fails the ask itself.
		plant func(rig *diagnosticsRig) string
		// before waits, once the held request arrived, for what the first read must have done
		// before its deadline passes; nil where it waits for nothing more.
		before func(t *testing.T, rig *diagnosticsRig, mark int)
		// refused is the pull request whose head row the database refuses to write during the first
		// read, 0 for none.
		refused int
		wants   []causeWant
		// failed is whether a failed claim holds the commit after the first read.
		failed bool
	}{
		{name: "the commit's pull requests held past the deadline", project: "CPA",
			plant: func(*diagnosticsRig) string { return pulls },
			wants: []causeWant{{dependencyCommitPulls, map[string]any{"repo": parityRepo, "commit": unheadedCommit}, githubDeadlineCause}}},
		{name: "the commit list of the pull request GitHub names past the commit held past the deadline", project: "CPB",
			plant: func(rig *diagnosticsRig) string {
				rig.namesPullPast()
				return messagesKey(parityRepo, 62)
			},
			wants: []causeWant{pastDeadline}},
		{name: "the commit list of the pull request GitHub names past the commit held past the deadline, and the store of the answer failing", project: "CPD",
			plant: func(rig *diagnosticsRig) string {
				rig.namesPullPast()
				return messagesKey(parityRepo, 62)
			},
			refused: 62,
			wants: []causeWant{pastDeadline,
				{dependencyStore, map[string]any{"repo": parityRepo, "commit": unheadedCommit}, "this test refuses the write of pull request 62"}}},
		{name: "the commit list of the pull request GitHub names at the commit held past the deadline", project: "CPE",
			plant: func(rig *diagnosticsRig) string {
				rig.namesUnattributedPull()
				return messagesKey(parityRepo, 62)
			},
			wants: []causeWant{pastDeadline}},
		{name: "the commit list of one pull request GitHub names past the commit held past the deadline, and another's answering 500", project: "CPF",
			plant: func(rig *diagnosticsRig) string {
				rig.github.answer(pulls, discoveryAnswered("["+parityOpenPullTitled(63, pastHeadCommit, "Tidy the docs")+","+
					parityOpenPullTitled(62, pastHeadCommit, "Tidy the build")+"]"))
				rig.github.answer(messagesKey(parityRepo, 63), discoveryServerError)
				return messagesKey(parityRepo, 62)
			},
			before: failedHistoryLine(63),
			wants:  []causeWant{pastDeadline, {dependencyHistory, map[string]any{"repo": parityRepo, "number": float64(63)}, "500"}}, failed: true},
		{name: "the commit list of the pull request GitHub names at the commit held past the deadline, and that of one it names past it answering 500", project: "CPG",
			plant: func(rig *diagnosticsRig) string {
				rig.github.answer(pulls, discoveryAnswered("["+parityOpenPullTitled(63, pastHeadCommit, "Tidy the docs")+","+
					parityOpenPullTitled(62, unheadedCommit, "Tidy the build")+"]"))
				rig.github.answer(messagesKey(parityRepo, 63), discoveryServerError)
				return messagesKey(parityRepo, 62)
			},
			before: failedHistoryLine(63),
			wants:  []causeWant{{dependencyHistory, map[string]any{"repo": parityRepo, "number": float64(63)}, "500"}}, failed: true},
		{name: "the commit's pull requests answering 502 at every try", project: "CPC",
			plant: func(rig *diagnosticsRig) string {
				rig.github.answer(pulls, discoveryBadGateway)
				return ""
			},
			wants: []causeWant{{dependencyCommitPulls, map[string]any{"repo": parityRepo, "commit": unheadedCommit}, "502"}}, failed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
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
			rig.github.holds(nil)
			rig.github.answer(pulls, discoveryAnswered("[]"))
			want := 1
			if row.failed {
				want = 0
			}
			_, asked := rig.read(t, discoveryWriter, "the second read")
			wantAsked(t, asked, pulls, want)
		})
	}
}

// failedHistoryLine waits, from mark, for the read's line that names pull request number of
// parityRepo and the 500 GitHub answered its history with: GitHub names number first, so the read
// writes that line before it waits on the history of the pull request it names after it.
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
