package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// results_fetch_join_test.go holds the join of a writer's fetch of a commit's pull requests by the
// later reads of the same server (commitPullFlights, comparisonReader.fetchPair): a read whose
// fetch of a pair starts while another read's fetch of it is under way, or has landed and not been
// released, takes that fetch's answer instead of asking GitHub, within its own deadline.

// joinDelta is how far a row moves the server's clock between the start of read A and the start of
// read B, so A's GitHub deadline passes before B's.
const joinDelta = 10 * time.Second

// heldAskTimeout is the GitHub client's bound of each call of a joinRig's server: longer than any
// row, so an ask GitHub holds ends only where the row lets it go or a read's deadline cuts it, and
// never by itself on a loaded runner, whose client would then ask again.
const heldAskTimeout = time.Hour

// heldAskAnswerBound is how long a row waits for a read that must answer while another read's ask
// is held at GitHub (heldAskTimeout): long past a read on a loaded runner.
const heldAskAnswerBound = 15 * time.Second

// raceC and raceD are the names of a third and a fourth read (raceRead).
const (
	raceC = "C"
	raceD = "D"
)

// joinRig is a diagnostics rig whose issue's Verification document holds k1, whose server runs on
// serverClock, a fake that stands until the row moves it, with testHistoryDeadline as each results
// read's GitHub deadline, and whose GitHub, gates and fetch hooks the row drives.
type joinRig struct {
	*diagnosticsRig
	serverClock *clocktest.Fake
	asks        *joinAsks
	gates       *raceGates
	fetches     *fetchHooks
}

// newJoinRig is a joinRig of project whose results computations hold slots call slots, their
// default where 0, and whose GitHub client bounds each call at heldAskTimeout.
func newJoinRig(t *testing.T, appKey, project string, slots int) *joinRig {
	t.Helper()
	clock := clocktest.New(historyClockStart)
	rig := newDiagnosticsRig(t, appKey, project, func(options *testServerOptions) {
		onTheClock(clock, slots)(options)
		options.githubRequestTimeout = heldAskTimeout
	})
	rig.upload(t, parityBeforeMergeCheck)
	gates := newRaceGates(t)
	gates.install(rig.served)
	return &joinRig{diagnosticsRig: rig, serverClock: clock, asks: newJoinAsks(t, rig), gates: gates, fetches: newFetchHooks(t, rig.served)}
}

// behindPull makes GitHub name, for each of shas, pull request 61 of parityRepo, open, titled after
// rig's issue and headed past them at newHeadCommit.
func behindPull(rig *diagnosticsRig, shas ...string) {
	for _, sha := range shas {
		rig.github.answer(pullsKey(parityRepo, sha), discoveryAnswered(parityOpenPull(61, newHeadCommit, rig.issue)))
	}
}

// behindAtUnheaded records k1's pass at unheadedCommit on rig's issue, for which GitHub names pull
// request 61 headed past it (behindPull).
func behindAtUnheaded(t *testing.T, rig *diagnosticsRig) {
	t.Helper()
	rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	behindPull(rig, unheadedCommit)
}

// mentionedAtUnheaded is behindAtUnheaded with pull request 61's body mentioning rig's issue under
// a title that names none, so no source above the commits' trailers decides it and a read of it
// reads its history.
func mentionedAtUnheaded(t *testing.T, rig *diagnosticsRig) {
	t.Helper()
	rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryAnswered("["+parityOpenPullMentioning(61, newHeadCommit, rig.issue)+"]"))
}

// joinOracle is caller's read alone, in summary's words, of an issue of a Dispatch of its own whose
// Verification document holds k1, which plant records results on and makes GitHub answer.
func joinOracle(t *testing.T, appKey, project string, caller discoveryCaller, plant func(t *testing.T, rig *diagnosticsRig)) string {
	t.Helper()
	rig := newDiagnosticsRig(t, appKey, project, nil)
	rig.upload(t, parityBeforeMergeCheck)
	plant(t, rig)
	read, _ := rig.read(t, caller, "the oracle's read alone")
	return rig.summary(read)
}

// wantOracle asserts that read answers as the oracle does (joinOracle).
func wantOracle(t *testing.T, rig *diagnosticsRig, read issueResults, who, oracle string) {
	t.Helper()
	if got := rig.summary(read); got != oracle {
		t.Errorf("%s answered\n%s\nwant the oracle's\n%s", who, got, oracle)
	}
}

// startNamed starts caller's read of rig's issue under ctx, carrying name (raceRead).
func startNamed(t *testing.T, rig *diagnosticsRig, ctx context.Context, name string, caller discoveryCaller) <-chan *httptest.ResponseRecorder {
	t.Helper()
	return rig.start(t, raceRead(ctx, name), caller)
}

// logged is every line rig's server wrote from mark, and the log_id of the last request line of a
// read of rig's issue among them.
func logged(t *testing.T, rig *diagnosticsRig, mark int) ([]map[string]any, string) {
	t.Helper()
	lines := logtest.JSONLines(t, rig.logged.String()[mark:])
	return lines, rig.logID(t, lines)
}

// wantOwnCause asserts that lines hold logID's line naming want, and none that names logID's own
// read as an earlier read's.
func wantOwnCause(t *testing.T, lines []map[string]any, logID string, want causeWant) {
	t.Helper()
	wantCause(t, lines, logID, want)
	for _, line := range causeLines(lines, logID, causeWant{want.dependency, want.fields, ""}) {
		if line["earlier_log_id"] == logID {
			t.Errorf("the read's line names its own read as an earlier read's: %v", line)
		}
	}
}

// joinAsks is what a row's GitHub does with the asks of a commit's pull requests and of a pull
// request's commit list before the rig's answers: it announces each on asked by its key, holds as
// many of a key as the row asks (holdFirst) until the row answers them (answer, letGo) or their
// request ends, and counts the asks of a commit's pull requests in flight at once (peak).
type joinAsks struct {
	mu             sync.Mutex
	holding        map[string]int
	held           map[string][]chan *discoveryAnswer
	open           bool
	asked          chan string
	inFlight, most int
}

func newJoinAsks(t *testing.T, rig *diagnosticsRig) *joinAsks {
	t.Helper()
	a := &joinAsks{holding: map[string]int{}, held: map[string][]chan *discoveryAnswer{}, asked: make(chan string, 256)}
	rig.github.holds(a.hold)
	testcleanup.Add(t, a.letGo)
	return a
}

// holdFirst holds the next count asks of key, and forgets every ask announced before it (a
// recorded result's read-through among them), so each next that follows waits for an ask made
// after it.
func (a *joinAsks) holdFirst(key string, count int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.holding[key] += count
	for {
		select {
		case <-a.asked:
		default:
			return
		}
	}
}

func (a *joinAsks) hold(w http.ResponseWriter, r *http.Request, key string) bool {
	pulls := strings.HasPrefix(key, "the pull requests of ")
	if !pulls && !strings.HasPrefix(key, "the commit messages of ") {
		return false
	}
	var wait chan *discoveryAnswer
	a.mu.Lock()
	if pulls {
		a.inFlight++
		a.most = max(a.most, a.inFlight)
	}
	if !a.open && a.holding[key] > 0 {
		a.holding[key]--
		wait = make(chan *discoveryAnswer, 1)
		a.held[key] = append(a.held[key], wait)
	}
	a.mu.Unlock()
	defer func() {
		if pulls {
			a.mu.Lock()
			a.inFlight--
			a.mu.Unlock()
		}
	}()
	a.asked <- key
	if wait == nil {
		return false
	}
	select {
	case given := <-wait:
		if given == nil {
			return false
		}
		given.write(w)
		return true
	case <-r.Context().Done():
		return true
	}
}

// answer answers the first held ask of key with the rig's answers.
func (a *joinAsks) answer(key string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.held[key]) == 0 {
		return
	}
	a.held[key][0] <- nil
	a.held[key] = a.held[key][1:]
}

// letGo answers every held ask, and every later one, with the rig's answers.
func (a *joinAsks) letGo() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.open = true
	for key, waits := range a.held {
		for _, wait := range waits {
			wait <- nil
		}
		delete(a.held, key)
	}
}

// next waits for the next ask of each of keys, in whatever order the asks come: a read's fetches
// run side by side, so its asks of two pairs reach GitHub in either order.
func (a *joinAsks) next(t *testing.T, what string, keys ...string) {
	t.Helper()
	owed := map[string]bool{}
	for _, key := range keys {
		owed[key] = true
	}
	for len(owed) > 0 {
		delete(owed, testwait.Receive(t, what, a.asked))
	}
}

// within reports whether an ask of key comes within d.
func (a *joinAsks) within(key string, d time.Duration) bool {
	end := time.Now().Add(d)
	for {
		asked, came := testwait.Within(a.asked, time.Until(end))
		if !came {
			return false
		}
		if asked == key {
			return true
		}
	}
}

// peak is the most asks of a commit's pull requests in flight at once.
func (a *joinAsks) peak() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.most
}

// fetchHooks are the server's hooks of a results read's fetches of commits' pull requests that a
// row watches: each read's end of planning (prefetched, server.resultsPrefetched), each fetch's
// start (started, server.resultsFetchRefused, which refuses none), each fetch that joins another
// read's flight (joined, server.resultsJoined), and the first fetch that asked GitHub itself, which
// a row can hold once it has returned (holdLanding, server.resultsFetched).
type fetchHooks struct {
	t          *testing.T
	prefetched chan struct{}
	started    chan string
	joined     chan string
	mu         sync.Mutex
	landing    *claimGate
	landed     bool
}

func newFetchHooks(t *testing.T, served *server) *fetchHooks {
	h := &fetchHooks{t: t, prefetched: make(chan struct{}, 16), started: make(chan string, 256), joined: make(chan string, 256)}
	served.resultsPrefetched = func() { h.prefetched <- struct{}{} }
	served.resultsFetchRefused = func(_, sha string) bool {
		h.started <- sha
		return false
	}
	served.resultsJoined = func(_, sha string) { h.joined <- sha }
	served.resultsFetched = func(string, string) {
		h.mu.Lock()
		gate := h.landing
		first := gate != nil && !h.landed
		h.landed = h.landed || first
		h.mu.Unlock()
		if !first {
			return
		}
		gate.reached.Do(func() { close(gate.arrived) })
		select {
		case <-gate.release:
		case <-h.t.Context().Done():
		}
	}
	return h
}

// holdLanding holds the first fetch that asks GitHub itself from now on once it has returned, until
// the gate opens.
func (h *fetchHooks) holdLanding() *claimGate {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.landing = &claimGate{arrived: make(chan struct{}), release: make(chan struct{})}
	testcleanup.Add(h.t, h.landing.open)
	return h.landing
}

// drained forgets every start announced so far.
func (h *fetchHooks) drained() {
	for {
		select {
		case <-h.started:
		default:
			return
		}
	}
}

// awaitStarts waits for count fetches to start.
func (h *fetchHooks) awaitStarts(t *testing.T, what string, count int) {
	t.Helper()
	for range count {
		testwait.Receive(t, what, h.started)
	}
}

// startA starts writer A's read of rig's issue, under a context the row ends with the returned
// leave, and waits for A's planning to end.
func (r *joinRig) startA(t *testing.T) (<-chan *httptest.ResponseRecorder, context.CancelFunc) {
	t.Helper()
	ctx, leave := context.WithCancel(t.Context())
	testcleanup.Add(t, leave)
	answer := startNamed(t, r.diagnosticsRig, ctx, raceA, discoveryWriter)
	testwait.Receive(t, "A's planning to end", r.fetches.prefetched)
	return answer, leave
}

// startB starts caller's read B of rig, an issue of the joinRig's server, under ctx, and waits for
// its planning to end and for its fetches of starts pairs to start.
func (r *joinRig) startB(t *testing.T, rig *diagnosticsRig, ctx context.Context, caller discoveryCaller, starts int) <-chan *httptest.ResponseRecorder {
	t.Helper()
	r.fetches.drained()
	answer := startNamed(t, rig, ctx, raceB, caller)
	testwait.Receive(t, "B's planning to end", r.fetches.prefetched)
	r.fetches.awaitStarts(t, "B's fetches to start", starts)
	return answer
}

// TestASecondReadJoinsAWritersCommitPullFetch holds, with reads A and B of one server, each row of
// the join: B's fetch of a pair, as it starts, joins A's fetch of it where that is under way or has
// landed and not been released, and takes A's answer as its own; it asks GitHub itself only where
// A's fetch was cut before it held a whole answer, and answers a GitHub failure of A's as A's.
func TestASecondReadJoinsAWritersCommitPullFetch(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	pulls := pullsKey(parityRepo, unheadedCommit)
	commitPulls := map[string]any{"repo": parityRepo, "commit": unheadedCommit}

	// (a) Writer A plans two pairs and GitHub holds its asks; writer B plans while they are held.
	// GitHub is asked about each pair once, and no more asks are in flight at once than A's. A's
	// caller then leaves and its asks land within its deadline; B waits at its claim until A's keep
	// pass holds its store of a landed answer under its claim, and a third read C that starts then
	// answers from A's answers with no ask. Control: the merged head, where B asks each pair again
	// and C asks the pair whose claim A holds.
	t.Run("(a) overlap", func(t *testing.T) {
		t.Parallel()
		plant := func(t *testing.T, rig *diagnosticsRig) {
			rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
			rig.record(t, passAtSecond, "k1", "pass", secondUnheadedCommit)
			behindPull(rig, unheadedCommit, secondUnheadedCommit)
		}
		oracle := joinOracle(t, appKey, "JAO", discoveryWriter, plant)
		rig := newJoinRig(t, appKey, "JAA", 0)
		plant(t, rig.diagnosticsRig)
		second := pullsKey(parityRepo, secondUnheadedCommit)
		rig.asks.holdFirst(pulls, 1)
		rig.asks.holdFirst(second, 1)
		both := []string{unheadedCommit, secondUnheadedCommit}
		bClaiming := rig.gates.holdAt(raceClaiming, raceB, both...)
		aStored := rig.gates.holdAt(raceStored, raceA, both...)
		before := rig.github.snapshot()
		aAnswer, leaveA := rig.startA(t)
		rig.asks.next(t, "A's asks of both commits to be held", pulls, second)
		bAnswer := rig.startB(t, rig.diagnosticsRig, t.Context(), discoveryWriter, 2)
		leaveA()
		rig.asks.letGo()
		testwait.Receive(t, "A's keep pass to hold its store of a landed answer under its claim", aStored.arrived)
		beforeC := rig.github.snapshot()
		cRead := rig.finish(t, testwait.Receive(t, "C's answer", startNamed(t, rig.diagnosticsRig, t.Context(), raceC, discoveryWriter)),
			discoveryWriter, "C's read")
		cAsked := rig.github.since(beforeC)
		bClaiming.open()
		bRead := rig.finish(t, testwait.Receive(t, "B's answer", bAnswer), discoveryWriter, "B's read")
		aStored.open()
		testwait.Receive(t, "A's cut read to return", aAnswer)
		asked := rig.github.since(before)
		wantAsked(t, asked, pulls, 1)
		wantAsked(t, asked, second, 1)
		wantAsked(t, cAsked, pulls, 0)
		wantAsked(t, cAsked, second, 0)
		if peak := rig.asks.peak(); peak != 2 {
			t.Errorf("%d asks of a commit's pull requests were in flight at once, want A's 2", peak)
		}
		wantOracle(t, rig.diagnosticsRig, bRead, "B", oracle)
		wantOracle(t, rig.diagnosticsRig, cRead, "C", oracle)
	})

	// (b) GitHub answers each try of A's ask 502, and B joins A's fetch while A's claim is in flight.
	// B answers the pair not known for read_failed, names A's read by its log_id and error, and asks
	// GitHub nothing. A read that plans after A has failed the claim is
	// TestEachNotKnownAnswerNamesItsCause's "a read inside another request's failed claim". Control:
	// the join removed (commitPullFlights.start never answers a standing flight), under which B asks
	// GitHub itself.
	t.Run("(b) a GitHub failure", func(t *testing.T) {
		t.Parallel()
		rig := newJoinRig(t, appKey, "JBF", 0)
		rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
		rig.github.answer(pulls, discoveryBadGateway)
		aClaimed := rig.gates.hold(raceClaimed, raceA)
		aAnswer, _ := rig.startA(t)
		testwait.Receive(t, "A to take the claim of the commit its failed fetch asked", aClaimed.arrived)
		mark, before := rig.logged.Len(), rig.github.snapshot()
		bRead := rig.finish(t, testwait.Receive(t, "B's answer", rig.startB(t, rig.diagnosticsRig, t.Context(), discoveryWriter, 1)),
			discoveryWriter, "B's read")
		lines, bID := logged(t, rig.diagnosticsRig, mark)
		aClaimed.open()
		testwait.Receive(t, "A's answer", aAnswer)
		wantAsked(t, rig.github.since(before), pulls, 0)
		rig.wantStands(t, bRead, "k1", passAtUnheaded, notKnownResult)
		wantEarlier(t, lines, bID, causeWant{dependencyCommitPulls, commitPulls, ""}, earlierAt(rig.gates.id(raceA), rig.clock.now(), "502"))
	})

	// (c) A's deadline cuts A's held ask, or a history read inside A's answer. B fetches the pair
	// itself within its own deadline and answers as the oracle does. In the first row pull request
	// 61's title names the issue alone, which decides above the trailers, so no read asks for its
	// history; in the second its body mentions the issue under a title that names none, so A reads
	// its history, which the row holds. A guard; its control removes the check of what a joined read
	// takes, under which B takes A's cut answer and reads not known.
	t.Run("(c) a cut fetch", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name, held, project string
			plant               func(t *testing.T, rig *diagnosticsRig)
			titleDecides        bool
		}{
			{"A's deadline cuts A's ask", pulls, "JCO", behindAtUnheaded, true},
			{"A's deadline cuts a history read inside A's answer", messagesKey(parityRepo, 61), "JCM", mentionedAtUnheaded, false},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				oracle := joinOracle(t, appKey, row.project, discoveryWriter, row.plant)
				rig := newJoinRig(t, appKey, "JCC", 0)
				row.plant(t, rig.diagnosticsRig)
				rig.asks.holdFirst(row.held, 1)
				aAnswer, _ := rig.startA(t)
				rig.asks.next(t, "A's ask to be held", row.held)
				awaitArmedAt(t, rig.serverClock, "A's GitHub deadline", historyClockStart.Add(testHistoryDeadline))
				rig.serverClock.Advance(joinDelta)
				bAnswer := rig.startB(t, rig.diagnosticsRig, t.Context(), discoveryWriter, 1)
				rig.serverClock.Advance(testHistoryDeadline - joinDelta)
				bRead := rig.finish(t, testwait.Receive(t, "B's answer", bAnswer), discoveryWriter, "B's read")
				testwait.Receive(t, "A's answer", aAnswer)
				wantOracle(t, rig.diagnosticsRig, bRead, "B", oracle)
				if row.titleDecides {
					wantAsked(t, rig.github.snapshot(), messagesKey(parityRepo, 61), 0)
				}
			})
		}
	})

	// (d) A's fetch has returned and is held before it lands, at the pair's first call of
	// server.resultsFetched, past B's own GitHub deadline; a joined read makes no call of that hook.
	// B's fetch joins A's, and B's pair answers not known with the deadline's cause, and B asks
	// GitHub nothing for it. Control: the join removed (commitPullFlights.start never answers a
	// standing flight), under which B's fetch joins nothing and the row's wait for B's join fails.
	t.Run("(d) the joined read's deadline first", func(t *testing.T) {
		t.Parallel()
		rig := newJoinRig(t, appKey, "JDD", 0)
		behindAtUnheaded(t, rig.diagnosticsRig)
		landing := rig.fetches.holdLanding()
		aAnswer, _ := rig.startA(t)
		testwait.Receive(t, "A's fetch to return and be held before it lands", landing.arrived)
		awaitArmedAt(t, rig.serverClock, "A's GitHub deadline", historyClockStart.Add(testHistoryDeadline))
		rig.serverClock.Advance(joinDelta)
		mark, before := rig.logged.Len(), rig.github.snapshot()
		bAnswer := rig.startB(t, rig.diagnosticsRig, t.Context(), discoveryWriter, 1)
		testwait.Receive(t, "B's fetch to join A's", rig.fetches.joined)
		awaitArmedAt(t, rig.serverClock, "B's GitHub deadline", historyClockStart.Add(joinDelta+testHistoryDeadline))
		rig.serverClock.Advance(testHistoryDeadline)
		response, came := testwait.Within(bAnswer, poolHoldBound)
		if !came {
			t.Errorf("B had not answered %s after its GitHub deadline passed while A's fetch was held: it waited past its deadline", poolHoldBound)
			landing.open()
			response = testwait.Receive(t, "B's answer once A's fetch lands", bAnswer)
		}
		bRead := rig.finish(t, response, discoveryWriter, "B's read")
		lines, bID := logged(t, rig.diagnosticsRig, mark)
		landing.open()
		testwait.Receive(t, "A's answer", aAnswer)
		wantAsked(t, rig.github.since(before), pulls, 0)
		rig.wantStands(t, bRead, "k1", passAtUnheaded, notKnownResult)
		wantCause(t, lines, bID, causeWant{dependencyCommitPulls, commitPulls, githubDeadlineCause})
	})

	// (e) A's answer holds pull request 62 headed at the commit, whose commit list GitHub answers
	// 502, so A's history read of it failed. B joins while A's claim is in flight, takes A's answer
	// with no ask, and its not-known names A's read as an earlier read's. Control: drop the history
	// errors a flight carries, under which B names errAttributionIncomplete with no earlier read.
	t.Run("(e) an earlier read's history", func(t *testing.T) {
		t.Parallel()
		rig := newJoinRig(t, appKey, "JEH", 0)
		rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
		rig.namesUnattributedPull()
		rig.github.answer(messagesKey(parityRepo, 62), discoveryBadGateway)
		aClaimed := rig.gates.hold(raceClaimed, raceA)
		aAnswer, _ := rig.startA(t)
		testwait.Receive(t, "A to take the claim of the commit", aClaimed.arrived)
		mark, before := rig.logged.Len(), rig.github.snapshot()
		bRead := rig.finish(t, testwait.Receive(t, "B's answer", rig.startB(t, rig.diagnosticsRig, t.Context(), discoveryWriter, 1)),
			discoveryWriter, "B's read")
		lines, bID := logged(t, rig.diagnosticsRig, mark)
		aClaimed.open()
		testwait.Receive(t, "A's answer", aAnswer)
		asked := rig.github.since(before)
		wantAsked(t, asked, pulls, 0)
		wantAsked(t, asked, messagesKey(parityRepo, 62), 0)
		rig.wantStands(t, bRead, "k1", passAtUnheaded, notKnownResult)
		wantEarlier(t, lines, bID, causeWant{dependencyHistory, map[string]any{"repo": parityRepo, "number": float64(62)}, "incomplete"},
			earlierAt(rig.gates.id(raceA), rig.clock.now(), "502"))
	})

	// (f) The database refuses A's write of pull request 61, so A releases its claim. B, which
	// joined A's fetch and waits at its claim until then, asks nothing, gets the claim and stores the
	// answer under its own claim once the database takes writes again. Control: a joined read that
	// rests on A's store, under which B asks GitHub.
	t.Run("(f) a failed store", func(t *testing.T) {
		t.Parallel()
		oracle := joinOracle(t, appKey, "JFO", discoveryWriter, behindAtUnheaded)
		rig := newJoinRig(t, appKey, "JFS", 0)
		behindAtUnheaded(t, rig.diagnosticsRig)
		database := rig.stack.rig.database
		refuseHeadWrites(t, database, 61)
		aClaiming := rig.gates.hold(raceClaiming, raceA)
		bClaiming := rig.gates.hold(raceClaiming, raceB)
		aAnswer, _ := rig.startA(t)
		testwait.Receive(t, "A to reach the claim of the commit", aClaiming.arrived)
		before := rig.github.snapshot()
		bAnswer := rig.startB(t, rig.diagnosticsRig, t.Context(), discoveryWriter, 1)
		testwait.Receive(t, "B to reach the claim of the commit", bClaiming.arrived)
		aClaiming.open()
		rig.finish(t, testwait.Receive(t, "A's answer", aAnswer), discoveryWriter, "A's read")
		if rows := learnedHeadRows(t, rig.discoveryRig); rows != 0 {
			t.Fatalf("Dispatch stores %d rows of pull request 61 after A's refused write, want none", rows)
		}
		allowHeadWrites(t, database)
		bClaiming.open()
		bRead := rig.finish(t, testwait.Receive(t, "B's answer", bAnswer), discoveryWriter, "B's read")
		asked := rig.github.since(before)
		wantAsked(t, asked, pulls, 0)
		wantAsked(t, asked, messagesKey(parityRepo, 61), 0)
		if rows := learnedHeadRows(t, rig.discoveryRig); rows != 1 {
			t.Errorf("Dispatch stores %d rows of pull request 61 after B's read, want the one B stored", rows)
		}
		wantOracle(t, rig.diagnosticsRig, bRead, "B", oracle)
	})

	// (g) B's caller leaves while B waits for A's fetch. A's fetch goes on, lands and is stored with
	// its whole-answer marker; GitHub is asked about the pair once, by A, and B leaves no claim in
	// flight. Control: the merged head, where B's own fetch asks.
	t.Run("(g) cancellation", func(t *testing.T) {
		t.Parallel()
		rig := newJoinRig(t, appKey, "JGC", 0)
		behindAtUnheaded(t, rig.diagnosticsRig)
		rig.asks.holdFirst(pulls, 1)
		before := rig.github.snapshot()
		aAnswer, _ := rig.startA(t)
		rig.asks.next(t, "A's ask to be held", pulls)
		ctx, leaveB := context.WithCancel(t.Context())
		bAnswer := rig.startB(t, rig.diagnosticsRig, ctx, discoveryWriter, 1)
		leaveB()
		rig.asks.answer(pulls)
		rig.finish(t, testwait.Receive(t, "A's answer", aAnswer), discoveryWriter, "A's read")
		testwait.Receive(t, "B, whose caller left, to return", bAnswer)
		wantAsked(t, rig.github.since(before), pulls, 1)
		now := rig.clock.now()
		answered, err := delivery.AnsweredCommitPulls(t.Context(), rig.stack.rig.database.Pool, []string{unheadedCommit}, now)
		if err != nil {
			t.Fatal(err)
		}
		if _, recorded := answered[[2]string{strings.ToLower(parityRepo), unheadedCommit}]; !recorded {
			t.Errorf("A's fetch left %v recorded with the whole-answer marker, want %s", answered, unheadedCommit)
		}
		if held := rig.served.commitPulls.Held(parityRepo, unheadedCommit, now); held == delivery.CommitPullInFlight {
			t.Errorf("%s is held %v after both reads, want no claim in flight", unheadedCommit, held)
		}
	})

	// (h) A read-only caller joins A's fetch while A holds the claim before its store: it answers as
	// the oracle, asks GitHub nothing for the pair and stores nothing. Control: the merged head,
	// where the read-only caller asks. A check with no control: a read-only joined read whose own
	// answers already name, at the same head, the pull request A's answer names answers as the
	// oracle. A guard: a read-only caller's own fetch registers no flight, so a writer that plans
	// while it runs fetches the pair itself and answers while that fetch's ask is still held; its
	// control registers the read-only caller's flight, under which the writer waits on that fetch.
	t.Run("(h) a read-only joined read", func(t *testing.T) {
		t.Parallel()
		t.Run("joins a writer's fetch", func(t *testing.T) {
			t.Parallel()
			oracle := joinOracle(t, appKey, "JHO", discoveryReadOnly, behindAtUnheaded)
			rig := newJoinRig(t, appKey, "JHR", 0)
			behindAtUnheaded(t, rig.diagnosticsRig)
			aClaimed := rig.gates.hold(raceClaimed, raceA)
			aAnswer, _ := rig.startA(t)
			testwait.Receive(t, "A to take the claim of the commit", aClaimed.arrived)
			before := rig.github.snapshot()
			bRead := rig.finish(t, testwait.Receive(t, "B's answer", rig.startB(t, rig.diagnosticsRig, t.Context(), discoveryReadOnly, 1)),
				discoveryReadOnly, "B's read")
			wantAsked(t, rig.github.since(before), pulls, 0)
			if rows := learnedHeadRows(t, rig.discoveryRig); rows != 0 {
				t.Errorf("Dispatch stores %d rows of pull request 61 while A holds its store, want none: the read-only read stores nothing", rows)
			}
			aClaimed.open()
			testwait.Receive(t, "A's answer", aAnswer)
			wantOracle(t, rig.diagnosticsRig, bRead, "the read-only read", oracle)
		})
		t.Run("whose own answers name the head A's answer names", func(t *testing.T) {
			t.Parallel()
			plant := func(t *testing.T, rig *diagnosticsRig) {
				rig.record(t, passAtSecond, "k1", "pass", secondUnheadedCommit)
				rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
				behindPull(rig, unheadedCommit, secondUnheadedCommit)
			}
			oracle := joinOracle(t, appKey, "JHP", discoveryReadOnly, plant)
			rig := newJoinRig(t, appKey, "JHQ", 0)
			other := rig.another(t, "JHS", parityBeforeMergeCheck)
			plant(t, other)
			rig.record(t, passAtSecond, "k1", "pass", secondUnheadedCommit)
			aClaimed := rig.gates.holdAt(raceClaimed, raceA, secondUnheadedCommit)
			aAnswer, _ := rig.startA(t)
			testwait.Receive(t, "A to take the claim of the commit", aClaimed.arrived)
			before := rig.github.snapshot()
			bRead := other.finish(t, testwait.Receive(t, "B's answer", rig.startB(t, other, t.Context(), discoveryReadOnly, 2)),
				discoveryReadOnly, "B's read")
			wantAsked(t, rig.github.since(before), pullsKey(parityRepo, secondUnheadedCommit), 0)
			aClaimed.open()
			testwait.Receive(t, "A's answer", aAnswer)
			wantOracle(t, other, bRead, "the read-only read", oracle)
		})
		t.Run("registers no flight of its own fetch", func(t *testing.T) {
			t.Parallel()
			rig := newJoinRig(t, appKey, "JHN", 0)
			behindAtUnheaded(t, rig.diagnosticsRig)
			rig.asks.holdFirst(pulls, 1)
			bAnswer := startNamed(t, rig.diagnosticsRig, t.Context(), raceB, discoveryReadOnly)
			rig.asks.next(t, "the read-only read's own ask to be held", pulls)
			cAnswer := startNamed(t, rig.diagnosticsRig, t.Context(), raceC, discoveryWriter)
			cDone, answered := testwait.Within(cAnswer, heldAskAnswerBound)
			if !answered {
				t.Errorf("the writer that planned while the read-only read's fetch ran had not answered %s after it started, "+
					"with that fetch's ask still held: it waited on that fetch", heldAskAnswerBound)
			}
			rig.asks.letGo()
			rig.finish(t, testwait.Receive(t, "the read-only read's answer", bAnswer), discoveryReadOnly, "the read-only read")
			if !answered {
				cDone = testwait.Receive(t, "the writer's answer", cAnswer)
			}
			rig.finish(t, cDone, discoveryWriter, "the writer's read")
		})
	})

	// (j) A's caller leaves while one of its planned pairs waits behind its one call slot, whose ask
	// GitHub holds. B, another issue whose result sits only at the queued pair's commit, plans after,
	// fetches that pair itself while A's ask is still held, and waits on no fetch of A's. A guard; its
	// control registers a flight at planning, under which B waits on a fetch that never starts.
	t.Run("(j) a queued pair", func(t *testing.T) {
		t.Parallel()
		onSecond := func(t *testing.T, rig *diagnosticsRig) {
			rig.record(t, passAtSecond, "k1", "pass", secondUnheadedCommit)
			behindPull(rig, secondUnheadedCommit)
		}
		oracle := joinOracle(t, appKey, "JJO", discoveryWriter, onSecond)
		rig := newJoinRig(t, appKey, "JJQ", 1)
		rig.record(t, passAtSecond, "k1", "pass", secondUnheadedCommit)
		rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
		behindPull(rig.diagnosticsRig, unheadedCommit)
		other := rig.another(t, "JJR", parityBeforeMergeCheck)
		onSecond(t, other)
		rig.asks.holdFirst(pulls, 1)
		aAnswer, leaveA := rig.startA(t)
		rig.asks.next(t, "A's first ask to be held", pulls)
		leaveA()
		bAnswer := startNamed(t, other, t.Context(), raceB, discoveryWriter)
		if !rig.asks.within(pullsKey(parityRepo, secondUnheadedCommit), poolHoldBound) {
			t.Errorf("B made no ask of %s within %s while A's ask of %s was held: it waited on A's queued fetch",
				secondUnheadedCommit, poolHoldBound, unheadedCommit)
		}
		bRead := other.finish(t, testwait.Receive(t, "B's answer", bAnswer), discoveryWriter, "B's read")
		rig.asks.letGo()
		testwait.Receive(t, "A's cut read to return", aAnswer)
		wantOracle(t, other, bRead, "B", oracle)
	})

	// (k) B leads a pair whose answer holds pull request 62 headed at the commit, whose history read
	// GitHub answered 502. A joins it once B's fetch has returned and, while B waits before its claim,
	// names B's read as an earlier read's; B's line names its own history read, not itself as an
	// earlier read. Control: B's recheck naming the row's stamp, under which B names its own read as
	// an earlier read's.
	t.Run("(k) a read's own stamp", func(t *testing.T) {
		t.Parallel()
		rig := newJoinRig(t, appKey, "JKS", 0)
		rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
		rig.namesUnattributedPull()
		rig.github.answer(messagesKey(parityRepo, 62), discoveryBadGateway)
		bClaiming := rig.gates.hold(raceClaiming, raceB)
		bAnswer := startNamed(t, rig.diagnosticsRig, t.Context(), raceB, discoveryWriter)
		rig.asks.next(t, "B's ask of the commit's pull requests", pulls)
		testwait.Receive(t, "B to reach the claim of the commit", bClaiming.arrived)
		mark, before := rig.logged.Len(), rig.github.snapshot()
		aRead := rig.finish(t, testwait.Receive(t, "A's answer", startNamed(t, rig.diagnosticsRig, t.Context(), raceA, discoveryWriter)),
			discoveryWriter, "A's read")
		aLines, aID := logged(t, rig.diagnosticsRig, mark)
		asked := rig.github.since(before)
		mark = rig.logged.Len()
		bClaiming.open()
		rig.finish(t, testwait.Receive(t, "B's answer", bAnswer), discoveryWriter, "B's read")
		bLines, bID := logged(t, rig.diagnosticsRig, mark)
		history := map[string]any{"repo": parityRepo, "number": float64(62)}
		wantAsked(t, asked, pulls, 0)
		wantAsked(t, asked, messagesKey(parityRepo, 62), 0)
		wantNotKnown(t, aRead, "k1")
		if aID == bID {
			t.Fatalf("A and B name one log_id %s, want one each", aID)
		}
		wantEarlier(t, aLines, aID, causeWant{dependencyHistory, history, "incomplete"}, earlierAt(bID, rig.clock.now(), "502"))
		wantOwnCause(t, bLines, bID, causeWant{dependencyHistory, history, "502"})
	})

	// (l) A's fetch fails and A waits before its claim, so B, which joined A's fetch, claims first;
	// the clock moves between A's fetch and B's claim. B answers read_failed naming A's read and
	// asks nothing, and the failed mark names A's read at A's fetch moment; A, refused by that mark,
	// names its own cause with no earlier read, and a later read C names A's read at that moment.
	// It holds where GitHub answers each try of A's ask 502, and where A's whole answer holds a head
	// past the commit whose history read GitHub answered 502. Controls: a failed mark under the
	// joined read's own id, under which A and C name B; a mark that records B's claim moment, under
	// which C's earlier_at is not A's fetch moment.
	t.Run("(l) the joined read claims first", func(t *testing.T) {
		t.Parallel()
		history := map[string]any{"repo": parityRepo, "number": float64(62)}
		for _, row := range []struct {
			name, project string
			plant         func(rig *joinRig)
			bWant, aWant  causeWant
			asked         []string
		}{
			{
				"A's ask fails", "JLC",
				func(rig *joinRig) { rig.github.answer(pulls, discoveryBadGateway) },
				causeWant{dependencyCommitPulls, commitPulls, ""}, causeWant{dependencyCommitPulls, commitPulls, "502"},
				[]string{pulls},
			},
			{
				"A's history read of a head past the commit fails", "JLH",
				func(rig *joinRig) {
					rig.namesPullPast()
					rig.github.answer(messagesKey(parityRepo, 62), discoveryBadGateway)
				},
				causeWant{dependencyHistory, history, ""}, causeWant{dependencyHistory, history, "502"},
				[]string{pulls, messagesKey(parityRepo, 62)},
			},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				rig := newJoinRig(t, appKey, row.project, 0)
				rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
				row.plant(rig)
				aClaiming := rig.gates.hold(raceClaiming, raceA)
				aMark := rig.logged.Len()
				aAnswer, _ := rig.startA(t)
				testwait.Receive(t, "A to reach the claim of the commit its fetch asked", aClaiming.arrived)
				aID, fetchedAt := rig.gates.id(raceA), rig.clock.now()
				rig.clock.advance(time.Minute)
				mark, before := rig.logged.Len(), rig.github.snapshot()
				bRead := rig.finish(t, testwait.Receive(t, "B's answer", rig.startB(t, rig.diagnosticsRig, t.Context(), discoveryWriter, 1)),
					discoveryWriter, "B's read")
				bLines, bID := logged(t, rig.diagnosticsRig, mark)
				bAsked := rig.github.since(before)
				for _, key := range row.asked {
					wantAsked(t, bAsked, key, 0)
				}
				failed, held := rig.served.commitPulls.FailedBy(parityRepo, unheadedCommit, rig.clock.now())
				if !held || failed.By != aID || !failed.At.Equal(fetchedAt) {
					t.Errorf("the failed mark on %s names %q at %s (held %t), want A's read %s at its fetch's moment %s",
						unheadedCommit, failed.By, failed.At, held, aID, fetchedAt)
				}
				aClaiming.open()
				aRead := rig.finish(t, testwait.Receive(t, "A's answer", aAnswer), discoveryWriter, "A's read")
				aLines := logtest.JSONLines(t, rig.logged.String()[aMark:])
				mark = rig.logged.Len()
				cRead, _ := rig.read(t, discoveryWriter, "C's read")
				cLines, cID := logged(t, rig.diagnosticsRig, mark)
				for _, read := range []issueResults{bRead, aRead, cRead} {
					wantNotKnown(t, read, "k1")
				}
				wantEarlier(t, bLines, bID, row.bWant, earlierAt(aID, fetchedAt, "502"))
				wantOwnCause(t, aLines, aID, row.aWant)
				wantEarlier(t, cLines, cID, causeWant{dependencyCommitPulls, commitPulls, "claim"}, earlierAt(aID, fetchedAt, "502"))
			})
		}
	})

	// (m) B joins A's fetch, B's caller leaves, and then A's deadline cuts A's held ask. B starts no
	// fetch of the pair once its request has ended, so GitHub is asked about the pair once, by A.
	// Control: a joined task that fetches on a cut flight after its request has ended.
	t.Run("(m) a cut flight after the joined read's caller has gone", func(t *testing.T) {
		t.Parallel()
		rig := newJoinRig(t, appKey, "JMG", 0)
		behindAtUnheaded(t, rig.diagnosticsRig)
		rig.asks.holdFirst(pulls, 1)
		before := rig.github.snapshot()
		aAnswer, _ := rig.startA(t)
		rig.asks.next(t, "A's ask to be held", pulls)
		awaitArmedAt(t, rig.serverClock, "A's GitHub deadline", historyClockStart.Add(testHistoryDeadline))
		rig.serverClock.Advance(joinDelta)
		ctx, leaveB := context.WithCancel(t.Context())
		bAnswer := rig.startB(t, rig.diagnosticsRig, ctx, discoveryWriter, 1)
		leaveB()
		rig.serverClock.Advance(testHistoryDeadline - joinDelta)
		testwait.Receive(t, "B, whose caller left, to return", bAnswer)
		testwait.Receive(t, "A's answer", aAnswer)
		wantAsked(t, rig.github.since(before), pulls, 1)
	})

	// (n) Writers B and C join A's fetch, and A's deadline cuts A's held ask while neither B's nor
	// C's has passed. GitHub gets one more ask for the pair, from B and C together. B and C are held
	// before their claims until D has answered, since either may lead the new fetch, and A before
	// its claim until both are held, so A's learn returns only after the new flight stands; a read
	// D that plans then joins that flight and asks nothing. Controls: a cut task that fetches
	// without looking at the map again, under which B and C ask twice; a removal by key alone,
	// under which D asks.
	t.Run("(n) several reads on one cut flight", func(t *testing.T) {
		t.Parallel()
		rig := newJoinRig(t, appKey, "JNS", 0)
		behindAtUnheaded(t, rig.diagnosticsRig)
		rig.asks.holdFirst(pulls, 1)
		aClaiming := rig.gates.hold(raceClaiming, raceA)
		bClaiming := rig.gates.hold(raceClaiming, raceB)
		cClaiming := rig.gates.hold(raceClaiming, raceC)
		before := rig.github.snapshot()
		aAnswer, _ := rig.startA(t)
		rig.asks.next(t, "A's ask to be held", pulls)
		awaitArmedAt(t, rig.serverClock, "A's GitHub deadline", historyClockStart.Add(testHistoryDeadline))
		rig.serverClock.Advance(joinDelta)
		bAnswer := rig.startB(t, rig.diagnosticsRig, t.Context(), discoveryWriter, 1)
		cAnswer := startNamed(t, rig.diagnosticsRig, t.Context(), raceC, discoveryWriter)
		testwait.Receive(t, "C's planning to end", rig.fetches.prefetched)
		rig.fetches.awaitStarts(t, "C's fetch to start", 1)
		rig.serverClock.Advance(testHistoryDeadline - joinDelta)
		for name, gate := range map[string]*claimGate{raceB: bClaiming, raceC: cClaiming} {
			if _, came := testwait.Within(gate.arrived, poolHoldBound); !came {
				t.Errorf("%s had not reached its claim %s after A's deadline cut the flight it joined", name, poolHoldBound)
			}
		}
		aClaiming.open()
		testwait.Receive(t, "A's answer", aAnswer)
		wantAsked(t, rig.github.since(before), pulls, 2)
		dBefore := rig.github.snapshot()
		dAnswer := startNamed(t, rig.diagnosticsRig, t.Context(), raceD, discoveryWriter)
		if _, came := testwait.Within(dAnswer, poolHoldBound); !came {
			t.Errorf("D had not answered %s after it started", poolHoldBound)
		}
		wantAsked(t, rig.github.since(dBefore), pulls, 0)
		bClaiming.open()
		cClaiming.open()
		testwait.Receive(t, "B's answer", bAnswer)
		testwait.Receive(t, "C's answer", cAnswer)
	})
}

// TestAReadPastItsGitHubDeadlineTakesALandedFlightsAnswer: a read whose GitHub deadline has already
// passed when its fetch joins a flight that has landed whole takes the leader's answer, which needs
// no GitHub call, every time. Control: one select of the landing and the deadline, which picks
// either at random, so some of the joins read the deadline's error.
func TestAReadPastItsGitHubDeadlineTakesALandedFlightsAnswer(t *testing.T) {
	t.Parallel()
	stop, end := context.WithCancelCause(t.Context())
	end(errResultsGitHubDeadline)
	fetchCtx := delivery.WithGitHubDeadline(t.Context(), stop)
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	flight := &commitPullFlight{
		landed: make(chan struct{}),
		pulls:  delivery.CommitPulls{Heads: []delivery.PullRequestHead{{Repo: parityRepo, Number: 61, HeadSHA: unheadedCommit, State: "open"}}},
		whole:  true,
		by:     raceA,
		at:     at,
	}
	close(flight.landed)
	c := &comparisonReader{}
	for join := range 64 {
		var read commitPullRead
		if c.joinFlight(fetchCtx, &read, flight) {
			t.Fatalf("join %d read the landed whole flight as cut", join)
		}
		if read.err != nil || !read.fetched || !read.whole || read.leader.By != raceA || len(read.pulls.Heads) != 1 {
			t.Fatalf("join %d: err %v, fetched %t, whole %t, leader %q, %d heads; want the leader %s's answer of 1 head with no error",
				join, read.err, read.fetched, read.whole, read.leader.By, len(read.pulls.Heads), raceA)
		}
	}
}

func TestAJoinedReadNamesItsLeadersErrorCutToTheCauseLimit(t *testing.T) {
	t.Parallel()
	failed := errors.New(strings.Repeat("a", 1025))
	want := strings.Repeat("a", 998) + " … (cut from 1025 bytes)"
	for _, row := range []struct {
		name    string
		flight  commitPullFlight
		earlier func(t *testing.T, read commitPullRead) delivery.EarlierRead
	}{
		{name: "the leader's ask failed", flight: commitPullFlight{err: failed},
			earlier: func(t *testing.T, read commitPullRead) delivery.EarlierRead {
				var earlier *delivery.EarlierReadError
				if !errors.As(read.err, &earlier) {
					t.Fatalf("the joined read's error %v names no earlier read", read.err)
				}
				return earlier.Read
			}},
		{name: "the leader's history read of a pull request failed", flight: commitPullFlight{
			pulls:     delivery.CommitPulls{Heads: []delivery.PullRequestHead{{Repo: parityRepo, Number: 62, HeadSHA: unheadedCommit, State: "open"}}},
			histories: map[int]error{62: failed},
		}, earlier: func(t *testing.T, read commitPullRead) delivery.EarlierRead {
			earlier, named := read.earlier[62]
			if !named {
				t.Fatalf("the joined read names no earlier read of #62's history: %v", read.earlier)
			}
			return earlier
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			flight := row.flight
			flight.landed, flight.whole, flight.by = make(chan struct{}), true, raceA
			close(flight.landed)
			var read commitPullRead
			if (&comparisonReader{}).joinFlight(t.Context(), &read, &flight) {
				t.Fatal("the join read the landed whole flight as cut")
			}
			earlier := row.earlier(t, read)
			if earlier.By != raceA {
				t.Errorf("the joined read names %q as the earlier read, want the leader %s", earlier.By, raceA)
			}
			if earlier.Cause != want {
				t.Errorf("the joined read names the leader's error as %d bytes ending %q, want %d bytes ending %q",
					len(earlier.Cause), earlier.Cause[max(0, len(earlier.Cause)-40):], len(want), want[len(want)-40:])
			}
		})
	}
}

// TestAFailedMarkNamesTheLeaderOnlyForCausesOfItsFlight: the failed mark of a claim names the read
// whose answer failed it, with that read's error: the leader of the fetch the read joined, with the
// errors the leader met, where every cause came from that fetch; and the read itself, at its claim,
// with every cause, where one cause is its own, such as its own fetch's history read of a pull
// request the joined answer names, or where it joined nothing. Control: a mark that names the
// leader whenever the read joined a fetch.
func TestAFailedMarkNamesTheLeaderOnlyForCausesOfItsFlight(t *testing.T) {
	t.Parallel()
	claimed := time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC)
	leader := delivery.EarlierRead{By: "the leader", At: claimed.Add(-time.Minute)}
	ctx := delivery.WithReadID(t.Context(), "the joined read")
	fromFlight := readCause{key: causeKey{dependency: dependencyHistory, repo: parityRepo, number: 62},
		err: earlierReadErr(errAttributionIncomplete, delivery.EarlierRead{By: leader.By, At: leader.At, Cause: "status 502"})}
	ownHistory := readCause{key: causeKey{dependency: dependencyHistory, repo: parityRepo, number: 63}, err: errors.New("status 500")}
	for _, row := range []struct {
		name            string
		read            commitPullRead
		causes          []readCause
		want            delivery.EarlierRead
		wantErr, notErr string
	}{
		{"every cause from the joined fetch", commitPullRead{leader: leader}, []readCause{fromFlight}, leader, "status 502", "incomplete"},
		{"a cause of the read's own beside one from the joined fetch", commitPullRead{leader: leader},
			[]readCause{fromFlight, ownHistory}, delivery.EarlierRead{By: "the joined read", At: claimed}, "status 500", ""},
		{"a read that joined nothing", commitPullRead{}, []readCause{ownHistory},
			delivery.EarlierRead{By: "the joined read", At: claimed}, "status 500", ""},
	} {
		failed, err := row.read.failedMark(ctx, claimed, row.causes)
		if failed.By != row.want.By || !failed.At.Equal(row.want.At) {
			t.Errorf("%s: the mark names %q at %s, want %q at %s", row.name, failed.By, failed.At, row.want.By, row.want.At)
		}
		if err == nil || !strings.Contains(err.Error(), row.wantErr) || row.notErr != "" && strings.Contains(err.Error(), row.notErr) {
			t.Errorf("%s: the mark's error is %v, want one naming %q and not %q", row.name, err, row.wantErr, row.notErr)
		}
	}
}

// TestOverlappingCutReadsLeaveAThirdReadItsPoolCall: two writer reads of an issue with more result
// commits than one read's call cap, each cut while GitHub holds every ask, keep no more of the
// pool's calls in flight than one read's cap, since the second joins the first's fetches; a third
// read of the API server, another issue's default read, has the branch compare it takes from the
// pool answered while they are held. Control: the merged head, where the second read's own
// fetches fill the pool and the third read's call waits.
func TestOverlappingCutReadsLeaveAThirdReadItsPoolCall(t *testing.T) {
	// Not parallel: its reads keep 32 of the pool's calls in flight, and each call's fetch takes a
	// connection of the server's shared pool (store's shared pool) for its statements and the
	// rate-limit ledger's read, more than one slot of the test connection budget
	// (testdb.SlotConnections). A serial test holds every test slot its binary took.
	rig := newPoolRig(t)
	cut := rig.issue(t, "the cut reads", "POOLJ", parityRepo, parityBeforeMergeCheck, "k1", 40)
	third := rig.issue(t, "the third read", "POOLK", parityRepo, parityDefaultBranchCheck, "d1", 2)
	planned := prefetched(rig.served)
	started := make(chan struct{}, 128)
	rig.served.resultsFetchRefused = func(string, string) bool {
		started <- struct{}{}
		return false
	}
	rig.github.reset()
	rig.github.hold(cut.name, third.name)
	start := func(ctx context.Context) <-chan *httptest.ResponseRecorder {
		request := newDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+cut.issue+"/results", nil, "alice").WithContext(ctx)
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			response := httptest.NewRecorder()
			rig.handler.ServeHTTP(response, request)
			answered <- response
		}()
		return answered
	}
	aCtx, leaveA := context.WithCancel(t.Context())
	defer leaveA()
	aAnswer := start(aCtx)
	testwait.Receive(t, "A's planning to end", planned)
	if _, full := rig.github.awaitHeld(resultsReadCallCap); !full {
		rig.github.letGo()
		t.Fatalf("A held fewer than its cap of %d asks at GitHub", resultsReadCallCap)
	}
	for range resultsReadCallCap {
		testwait.Receive(t, "A's fetches to start", started)
	}
	bCtx, leaveB := context.WithCancel(t.Context())
	defer leaveB()
	bAnswer := start(bCtx)
	testwait.Receive(t, "B's planning to end", planned)
	for range resultsReadCallCap {
		testwait.Receive(t, "B's fetches to start", started)
	}
	leaveA()
	leaveB()
	thirdAnswer := rig.start(t, third)
	for answered := false; !answered; {
		key, came := testwait.Within(rig.github.arrived, poolHoldBound)
		if !came {
			t.Errorf("no call of the third read reached GitHub within %s while the two cut reads' asks were held: the pool was full", poolHoldBound)
			break
		}
		answered = rig.github.ownerOf(key) == third.name
	}
	rig.github.letGo()
	rig.finish(t, third, "d1", thirdAnswer)
	testwait.Receive(t, "A to return", aAnswer)
	testwait.Receive(t, "B to return", bAnswer)
	if peak := rig.github.peakOf(cut.name); peak > resultsReadCallCap {
		t.Errorf("%d asks of the cut reads were in flight at once, want at most one read's cap of %d", peak, resultsReadCallCap)
	}
}
