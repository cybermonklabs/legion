package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const joinDelta = 10 * time.Second

const heldAskTimeout = time.Hour

const heldAskAnswerBound = 15 * time.Second

const (
	raceC = "C"
	raceD = "D"
)

type joinRig struct {
	*diagnosticsRig
	serverClock *clocktest.Fake
	asks        *joinAsks
	gates       *raceGates
	fetches     *fetchHooks
}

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

func behindPull(rig *diagnosticsRig, shas ...string) {
	for _, sha := range shas {
		rig.github.answer(pullsKey(parityRepo, sha), discoveryAnswered(parityOpenPull(61, newHeadCommit, rig.issue)))
	}
}

func behindAtUnheaded(t *testing.T, rig *diagnosticsRig) {
	t.Helper()
	rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	behindPull(rig, unheadedCommit)
}

func mentionedAtUnheaded(t *testing.T, rig *diagnosticsRig) {
	t.Helper()
	rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryAnswered("["+parityOpenPullMentioning(61, newHeadCommit, rig.issue)+"]"))
}

func parentHistoryAtUnheaded(t *testing.T, rig *diagnosticsRig) {
	t.Helper()
	rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	rig.stack.github.namesParentPulls(unheadedCommit, fmt.Sprintf(`[{"number":22415,"title":"Fix the popup","body":"",
		"html_url":"https://github.com/%s/pull/22415","state":"open","merged":false,"updated_at":"2026-12-10T05:13:17Z",
		"head":{"ref":"fix-the-popup","sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main","repo":{"full_name":%q}}}]`,
		parityParentRepo, unheadedCommit, parityRepo, parityParentRepo))
	rig.github.answer(messagesKey(parityParentRepo, 22415), discoveryAnsweredJSON([]map[string]any{
		{"sha": unheadedCommit, "commit": map[string]any{"message": "Fix the popup\n\nDispatch: " + rig.issue}},
	}))
}

func joinOracle(t *testing.T, appKey, project string, caller discoveryCaller, plant func(t *testing.T, rig *diagnosticsRig)) string {
	t.Helper()
	rig := newDiagnosticsRig(t, appKey, project, nil)
	rig.upload(t, parityBeforeMergeCheck)
	plant(t, rig)
	read, _ := rig.read(t, caller, "the oracle's read alone")
	return rig.summary(read)
}

func wantOracle(t *testing.T, rig *diagnosticsRig, read issueResults, who, oracle string) {
	t.Helper()
	if got := rig.summary(read); got != oracle {
		t.Errorf("%s answered\n%s\nwant the oracle's\n%s", who, got, oracle)
	}
}

func startNamed(t *testing.T, rig *diagnosticsRig, ctx context.Context, name string, caller discoveryCaller) <-chan *httptest.ResponseRecorder {
	t.Helper()
	return rig.start(t, raceRead(ctx, name), caller)
}

func logged(t *testing.T, rig *diagnosticsRig, mark int) ([]map[string]any, string) {
	t.Helper()
	lines := logtest.JSONLines(t, rig.logged.String()[mark:])
	return lines, rig.logID(t, lines)
}

func wantOwnCause(t *testing.T, lines []map[string]any, logID string, want causeWant) {
	t.Helper()
	wantCause(t, lines, logID, want)
	for _, line := range causeLines(lines, logID, causeWant{want.dependency, want.fields, ""}) {
		if line["earlier_log_id"] == logID {
			t.Errorf("the read's line names its own read as an earlier read's: %v", line)
		}
	}
}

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

func (a *joinAsks) answer(key string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.held[key]) == 0 {
		return
	}
	a.held[key][0] <- nil
	a.held[key] = a.held[key][1:]
}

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

func (a *joinAsks) peak() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.most
}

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

func (h *fetchHooks) holdLanding() *claimGate {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.landing = &claimGate{arrived: make(chan struct{}), release: make(chan struct{})}
	testcleanup.Add(h.t, h.landing.open)
	return h.landing
}

func (h *fetchHooks) drained() {
	for {
		select {
		case <-h.started:
		default:
			return
		}
	}
}

func (h *fetchHooks) awaitStarts(t *testing.T, what string, count int) {
	t.Helper()
	for range count {
		testwait.Receive(t, what, h.started)
	}
}

func (r *joinRig) startA(t *testing.T) (<-chan *httptest.ResponseRecorder, context.CancelFunc) {
	t.Helper()
	ctx, leave := context.WithCancel(t.Context())
	testcleanup.Add(t, leave)
	answer := startNamed(t, r.diagnosticsRig, ctx, raceA, discoveryWriter)
	testwait.Receive(t, "A's planning to end", r.fetches.prefetched)
	return answer, leave
}

func (r *joinRig) startB(t *testing.T, rig *diagnosticsRig, ctx context.Context, caller discoveryCaller, starts int) <-chan *httptest.ResponseRecorder {
	t.Helper()
	r.fetches.drained()
	answer := startNamed(t, rig, ctx, raceB, caller)
	testwait.Receive(t, "B's planning to end", r.fetches.prefetched)
	r.fetches.awaitStarts(t, "B's fetches to start", starts)
	return answer
}

func (r *joinRig) startQueuedB(t *testing.T, caller discoveryCaller) (<-chan *httptest.ResponseRecorder, map[string]int) {
	t.Helper()
	r.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	r.record(t, passAtSecond, "k1", "pass", secondUnheadedCommit)
	r.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryAnswered(parityOpenPull(61, unheadedCommit, r.issue)))
	second := pullsKey(parityRepo, secondUnheadedCommit)
	r.github.answer(second, discoveryAnswered("[]"))
	before := r.github.snapshot()
	r.asks.holdFirst(second, 1)
	answer := r.startB(t, r.diagnosticsRig, t.Context(), caller, 1)
	r.asks.next(t, "B's first ask to hold its queued pair", second)
	return answer, before
}

func wantQueuedHead(t *testing.T, rig *diagnosticsRig, read issueResults) {
	t.Helper()
	head := fmt.Sprintf("pull request 61 at %.7s", unheadedCommit)
	wantComparedWith(t, read, "k1", head)
	rig.wantStands(t, read, "k1", passAtUnheaded, model.CommitAtBasis+" "+head)
	rig.wantStands(t, read, "k1", passAtSecond, model.CommitOtherCommit)
	wantPass(t, read, "k1", model.PassStandsYes, head+": yes")
}

func TestAQueuedFetchDoesNotRepeatAPairAnotherReadFinished(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	pulls := pullsKey(parityRepo, unheadedCommit)
	second := pullsKey(parityRepo, secondUnheadedCommit)
	for _, terminal := range []string{"completed", "failed"} {
		t.Run(terminal, func(t *testing.T) {
			forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
				rig := newJoinRig(t, appKey, "JQTERM", 1)
				leader := rig.another(t, "JQLEAD", parityBeforeMergeCheck)
				leader.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
				bAnswer, before := rig.startQueuedB(t, caller)
				if terminal == "failed" {
					rig.github.answer(pulls, discoveryServerError)
				}
				aAt := rig.clock.now()
				aAnswer := startNamed(t, leader, t.Context(), raceA, discoveryWriter)
				testwait.Receive(t, "A's planning to end while B's pair stays queued", rig.fetches.prefetched)
				aRead := leader.finish(t, testwait.Receive(t, "A to finish and release its fetch", aAnswer), discoveryWriter, "A's read")
				if terminal == "failed" {
					wantNotKnown(t, aRead, "k1")
				}
				wantAsked(t, rig.github.since(before), pulls, 1)
				aID := rig.gates.id(raceA)
				mark, afterA := rig.logged.Len(), rig.github.snapshot()
				rig.clock.advance(time.Minute)
				rig.github.answer(pulls, discoveryAnswered(parityOpenPull(61, unheadedCommit, rig.issue)))
				rig.asks.answer(second)
				bRead := rig.finish(t, testwait.Receive(t, "B's answer after A finished its queued pair", bAnswer), caller, "B's queued read")
				wantAsked(t, rig.github.since(afterA), pulls, 0)
				wantAsked(t, rig.github.since(before), pulls, 1)
				wantAsked(t, rig.github.since(before), second, 1)
				if terminal == "completed" {
					wantQueuedHead(t, rig.diagnosticsRig, bRead)
					return
				}
				rig.wantStands(t, bRead, "k1", passAtUnheaded, notKnownResult)
				wantPass(t, bRead, "k1", notKnownPass)
				lines, bID := logged(t, rig.diagnosticsRig, mark)
				failure := causeWant{dependencyCommitPulls, map[string]any{"repo": parityRepo, "commit": unheadedCommit}, "claim"}
				if aID == "" || aID == bID {
					t.Fatalf("A's read ID is %q and B's is %q, want distinct named reads", aID, bID)
				}
				wantEarlier(t, lines, bID, failure, earlierAt(aID, aAt, "500"))
				wantCauseOnceFor(t, lines, bID, failure, "k1")
				rig.clock.advance(delivery.CommitPullReadStaleAfter)
				recovered, asked := rig.read(t, discoveryWriter, "the writer after the failed claim expires")
				wantAsked(t, asked, pulls, 1)
				wantQueuedHead(t, rig.diagnosticsRig, recovered)
			})
		})
	}
}

func TestAQueuedFetchStillReadsAPairClaimedWhileItWaited(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	pulls := pullsKey(parityRepo, unheadedCommit)
	second := pullsKey(parityRepo, secondUnheadedCommit)
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig := newJoinRig(t, appKey, "JQHELD", 1)
		bClaiming := rig.gates.hold(raceClaiming, raceB)
		bAnswer, before := rig.startQueuedB(t, caller)
		claimed := rig.clock.now()
		if !rig.served.commitPulls.Claim(parityRepo, unheadedCommit, claimed) {
			t.Fatalf("the test's own claim on B's queued pair %s was refused", unheadedCommit)
		}
		testcleanup.Add(t, func() { rig.served.commitPulls.Release(parityRepo, unheadedCommit, claimed) })
		rig.asks.answer(second)
		testwait.Receive(t, "B's speculative fetch to land before its claim", bClaiming.arrived)
		wantAsked(t, rig.github.since(before), pulls, 1)
		rig.served.commitPulls.Release(parityRepo, unheadedCommit, claimed)
		bClaiming.open()
		bRead := rig.finish(t, testwait.Receive(t, "B's answer after the held claim is released", bAnswer), caller, "B's queued read")
		wantAsked(t, rig.github.since(before), pulls, 1)
		wantAsked(t, rig.github.since(before), second, 1)
		wantQueuedHead(t, rig.diagnosticsRig, bRead)
		next, asked := rig.read(t, discoveryWriter, "the writer after B releases its fetch")
		want := 0
		if caller == discoveryReadOnly {
			want = 1
		}
		wantAsked(t, asked, pulls, want)
		wantQueuedHead(t, rig.diagnosticsRig, next)
	})
}

// TestASecondReadJoinsAWritersCommitPullFetch holds, with reads A and B of one server, the join:
// B's fetch of a pair, as it starts, joins A's fetch of it where that is under way or has landed and
// not been released, and takes A's answer as its own.
func TestASecondReadJoinsAWritersCommitPullFetch(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	pulls := pullsKey(parityRepo, unheadedCommit)

	t.Run("(a) overlap", func(t *testing.T) {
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

	t.Run("(f) a failed store", func(t *testing.T) {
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
}

func TestAReadOnlyReadJoinsAWritersCommitPullFetch(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	pulls := pullsKey(parityRepo, unheadedCommit)

	t.Run("(h) a read-only joined read", func(t *testing.T) {
		t.Run("joins a writer's fetch", func(t *testing.T) {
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
	})
}

func TestAWriterWaitsOnNoFetchItCannotJoin(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	pulls := pullsKey(parityRepo, unheadedCommit)

	t.Run("(h) a read-only joined read", func(t *testing.T) {
		t.Run("registers no flight of its own fetch", func(t *testing.T) {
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

	t.Run("(j) a queued pair", func(t *testing.T) {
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
}

func TestAJoinedReadAnswersItsLeadersGitHubFailureAsTheLeaders(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	pulls := pullsKey(parityRepo, unheadedCommit)
	commitPulls := map[string]any{"repo": parityRepo, "commit": unheadedCommit}

	t.Run("(b) a GitHub failure", func(t *testing.T) {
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

	t.Run("(e) an earlier read's history", func(t *testing.T) {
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

	t.Run("(k) a read's own stamp", func(t *testing.T) {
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
}

func TestAJoinedReadThatClaimsFirstMarksTheCommitFailedByItsLeader(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	pulls := pullsKey(parityRepo, unheadedCommit)
	commitPulls := map[string]any{"repo": parityRepo, "commit": unheadedCommit}

	t.Run("(l) the joined read claims first", func(t *testing.T) {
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
}

type cutFetchRow struct {
	name, held, project string
	plant               func(t *testing.T, rig *diagnosticsRig)
	titleDecides        bool
}

func joinCutFetches(t *testing.T, appKey string, rows []cutFetchRow) {
	t.Helper()
	pulls := pullsKey(parityRepo, unheadedCommit)
	t.Run("(c) a cut fetch", func(t *testing.T) {
		for _, row := range rows {
			t.Run(row.name, func(t *testing.T) {
				oracle := joinOracle(t, appKey, row.project, discoveryWriter, row.plant)
				rig := newJoinRig(t, appKey, "JCC", 0)
				row.plant(t, rig.diagnosticsRig)
				rig.asks.holdFirst(row.held, 1)
				bClaiming := rig.gates.hold(raceClaiming, raceB)
				before := rig.github.snapshot()
				aAnswer, _ := rig.startA(t)
				rig.asks.next(t, "A's ask to be held", row.held)
				awaitArmedAt(t, rig.serverClock, "A's GitHub deadline", historyClockStart.Add(testHistoryDeadline))
				rig.serverClock.Advance(joinDelta)
				bAnswer := rig.startB(t, rig.diagnosticsRig, t.Context(), discoveryWriter, 1)
				testwait.Receive(t, "B's fetch to join A's", rig.fetches.joined)
				rig.serverClock.Advance(testHistoryDeadline - joinDelta)
				testwait.Receive(t, "A's answer", aAnswer)
				bClaiming.open()
				bRead := rig.finish(t, testwait.Receive(t, "B's answer", bAnswer), discoveryWriter, "B's read")
				asked := rig.github.since(before)
				wantAsked(t, asked, pulls, 2)
				wantAsked(t, asked, row.held, 2)
				wantOracle(t, rig.diagnosticsRig, bRead, "B", oracle)
				if row.titleDecides {
					wantAsked(t, rig.github.snapshot(), messagesKey(parityRepo, 61), 0)
				}
			})
		}
	})
}

func TestAReadAsksGitHubAgainWhereADeadlineCutTheAskOfTheFetchItJoined(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	pulls := pullsKey(parityRepo, unheadedCommit)

	joinCutFetches(t, appKey, []cutFetchRow{
		{"A's deadline cuts A's ask", pulls, "JCO", behindAtUnheaded, true},
	})

	t.Run("(n) several reads on one cut flight", func(t *testing.T) {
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

func TestAReadAsksGitHubAgainWhereADeadlineCutAHistoryReadOfTheFetchItJoined(t *testing.T) {
	t.Parallel()
	joinCutFetches(t, fixtureAppPEM(t), []cutFetchRow{
		{"A's deadline cuts a history read inside A's answer", messagesKey(parityRepo, 61), "JCM", mentionedAtUnheaded, false},
		{"A's deadline cuts the history read of the fork's parent's pull request inside A's answer",
			messagesKey(parityParentRepo, 22415), "JCP", parentHistoryAtUnheaded, false},
	})
}

func TestAJoinedReadKeepsTheFailureItsLeaderMetBesideADeadlineCut(t *testing.T) {
	t.Parallel()
	rig := newJoinRig(t, fixtureAppPEM(t), "JCF", 0)
	pulls, cut := pullsKey(parityRepo, unheadedCommit), messagesKey(parityRepo, 62)
	rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	rig.github.answer(pulls, discoveryAnswered("["+parityOpenPullTitled(63, pastHeadCommit, "Tidy the docs")+","+
		parityOpenPullTitled(62, pastHeadCommit, "Tidy the build")+"]"))
	rig.github.answer(messagesKey(parityRepo, 63), discoveryServerError)
	rig.asks.holdFirst(cut, 1)
	bJoined := &claimGate{arrived: make(chan struct{}), release: make(chan struct{})}
	testcleanup.Add(t, bJoined.open)
	rig.served.resultsJoined = func(string, string) {
		bJoined.reached.Do(func() { close(bJoined.arrived) })
		select {
		case <-bJoined.release:
		case <-t.Context().Done():
		}
	}
	mark, before := rig.logged.Len(), rig.github.snapshot()
	aAnswer, _ := rig.startA(t)
	rig.asks.next(t, "A's history read of #62 to be held", cut)
	failedHistoryLine(63)(t, rig.diagnosticsRig, mark)
	awaitArmedAt(t, rig.serverClock, "A's GitHub deadline", historyClockStart.Add(testHistoryDeadline))
	rig.serverClock.Advance(joinDelta)
	bAnswer := rig.startB(t, rig.diagnosticsRig, t.Context(), discoveryWriter, 1)
	testwait.Receive(t, "B's fetch to find A's", bJoined.arrived)
	aAt := rig.clock.now()
	rig.serverClock.Advance(testHistoryDeadline - joinDelta)
	testwait.Receive(t, "A to fail its claim and answer", aAnswer)
	rig.clock.advance(time.Minute)
	rig.github.answer(pulls, discoveryAnswered(parityOpenPull(61, unheadedCommit, rig.issue)))
	mark = rig.logged.Len()
	bJoined.open()
	bRead := rig.finish(t, testwait.Receive(t, "B's answer", bAnswer), discoveryWriter, "B's read")
	lines, bID := logged(t, rig.diagnosticsRig, mark)
	wantAsked(t, rig.github.since(before), pulls, 1)
	wantAsked(t, rig.github.since(before), cut, 1)
	wantAsked(t, rig.github.since(before), messagesKey(parityRepo, 63), 1)
	rig.wantStands(t, bRead, "k1", passAtUnheaded, notKnownResult)
	failure := causeWant{dependencyCommitPulls, map[string]any{"repo": parityRepo, "commit": unheadedCommit}, "claim"}
	wantEarlier(t, lines, bID, failure, earlierAt(rig.gates.id(raceA), aAt, "500"))
	wantCauseOnceFor(t, lines, bID, failure, "k1")
}

func TestAJoinedReadEndsAtItsOwnDeadlineOrCaller(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	pulls := pullsKey(parityRepo, unheadedCommit)
	commitPulls := map[string]any{"repo": parityRepo, "commit": unheadedCommit}

	t.Run("(d) the joined read's deadline first", func(t *testing.T) {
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

	t.Run("(g) cancellation", func(t *testing.T) {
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

	t.Run("(m) a cut flight after the joined read's caller has gone", func(t *testing.T) {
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
			histories: map[pullHistoryKey]error{{repo: parityRepo, number: 62, head: unheadedCommit}: failed},
		}, earlier: func(t *testing.T, read commitPullRead) delivery.EarlierRead {
			earlier, named := read.earlier[pullHistoryKey{repo: parityRepo, number: 62, head: unheadedCommit}]
			if !named {
				t.Fatalf("the joined read names no earlier read of #62's history: %v", read.earlier)
			}
			return earlier
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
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

func TestAJoinedPartialAnswerNamesTheLeadersFailedHistoryRead(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	for _, head := range []string{pastHeadCommit, unheadedCommit} {
		for _, credit := range []string{"no issue", "another issue"} {
			for _, caller := range discoveryCallers {
				t.Run(fmt.Sprintf("%s/%s/%s", head[:7], credit, caller.who), func(t *testing.T) {
					rig := newJoinRig(t, appKey, "JPH", 0)
					pulls := pullsKey(parityRepo, unheadedCommit)
					rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
					body := ""
					if credit == "another issue" {
						other := issueInRepository(t, rig.stack.rig.handler, "JPO", parityRepo, "Other work")
						body = "Follows " + other.Key + "."
					}
					parentPull := fmt.Sprintf(`{"number":22415,"title":"Tidy the popup","body":"","html_url":"https://github.com/%s/pull/22415",
						"state":"open","merged":false,"updated_at":"2026-12-10T05:13:17Z",
						"head":{"ref":"fix","sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main","repo":{"full_name":%q}}}`,
						parityParentRepo, unheadedCommit, parityRepo, parityParentRepo)
					rig.github.answer(pulls, discoveryAnswered("["+parityOpenPullText(62, head, "Tidy the build", body, parityPullUpdatedAt)+","+parentPull+"]"))
					rig.github.answer(messagesKey(parityRepo, 62), discoveryBadGateway)
					rig.github.answer(parityInstallation+" of "+parityParentRepo, discoveryServerError)
					aClaimed := rig.gates.hold(raceClaimed, raceA)
					aAnswer, _ := rig.startA(t)
					testwait.Receive(t, "A to take the claim of the commit", aClaimed.arrived)
					aID := rig.gates.id(raceA)
					mark, before := rig.logged.Len(), rig.github.snapshot()
					bRead := rig.finish(t, testwait.Receive(t, "B's answer", rig.startB(t, rig.diagnosticsRig, t.Context(), caller, 1)),
						caller, "B's read")
					lines, bID := logged(t, rig.diagnosticsRig, mark)
					aClaimed.open()
					testwait.Receive(t, "A's answer", aAnswer)
					asked := rig.github.since(before)
					wantAsked(t, asked, pulls, 0)
					wantAsked(t, asked, messagesKey(parityRepo, 62), 0)
					rig.wantStands(t, bRead, "k1", passAtUnheaded, notKnownResult)
					installation := causeWant{dependencyCommitPulls, map[string]any{"repo": parityRepo, "commit": unheadedCommit}, ""}
					history := causeWant{dependencyHistory, map[string]any{"repo": parityRepo, "number": float64(62)}, ""}
					wantEarlier(t, lines, bID, installation, earlierAt(aID, rig.clock.now(), "installed"))
					wantEarlier(t, lines, bID, history, earlierAt(aID, rig.clock.now(), "502"))
					wantCauseOnceFor(t, lines, bID, installation, "k1")
					wantCauseOnceFor(t, lines, bID, history, "k1")
					all := logtest.JSONLines(t, rig.logged.String())
					wantOwnCause(t, all, aID, history)
					wantCauseOnceFor(t, all, aID, history, "k1")
					if failed, held := rig.served.commitPulls.FailedBy(parityRepo, unheadedCommit, rig.clock.now()); !held || failed.By != aID || !strings.Contains(failed.Cause, "502") || !strings.Contains(failed.Cause, "installed") {
						t.Errorf("failed claim is %+v (held %t), want A's identity and both actual failures", failed, held)
					}
				})
			}
		}
	}
}

func TestAJoinedPartialAnswerKeepsHistoryCausesAfterTheLeaderFailsItsClaim(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig := newJoinRig(t, appKey, "JPHFAIL", 0)
		rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
		parentPull := fmt.Sprintf(`{"number":22415,"title":"Tidy the popup","body":"","html_url":"https://github.com/%s/pull/22415",
			"state":"open","merged":false,"updated_at":"2026-12-10T05:13:17Z",
			"head":{"ref":"fix","sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main","repo":{"full_name":%q}}}`,
			parityParentRepo, unheadedCommit, parityRepo, parityParentRepo)
		pulls := pullsKey(parityRepo, unheadedCommit)
		rig.github.answer(pulls, discoveryAnswered("["+parityOpenPullTitled(62, unheadedCommit, "Tidy the build")+","+parentPull+"]"))
		rig.github.answer(messagesKey(parityRepo, 62), discoveryBadGateway)
		rig.github.answer(parityInstallation+" of "+parityParentRepo, discoveryServerError)
		aClaimed := rig.gates.hold(raceClaimed, raceA)
		bClaiming := rig.gates.hold(raceClaiming, raceB)
		aAnswer, _ := rig.startA(t)
		testwait.Receive(t, "A to take the commit's claim", aClaimed.arrived)
		aID := rig.gates.id(raceA)
		mark, before := rig.logged.Len(), rig.github.snapshot()
		bAnswer := rig.startB(t, rig.diagnosticsRig, t.Context(), caller, 1)
		testwait.Receive(t, "B to read the empty stored heads before applying its joined answer", bClaiming.arrived)
		aClaimed.open()
		testwait.Receive(t, "A to store the head and fail its claim", aAnswer)
		if failed, held := rig.served.commitPulls.FailedBy(parityRepo, unheadedCommit, rig.clock.now()); !held ||
			failed.By != aID || !strings.Contains(failed.Cause, "502") || !strings.Contains(failed.Cause, "installed") {
			t.Errorf("A's failed claim is %+v (held %t), want A and both failures before B applies its joined answer", failed, held)
		}
		bClaiming.open()
		read := rig.finish(t, testwait.Receive(t, "B's answer", bAnswer), caller, "B after A failed its claim")
		lines := logtest.JSONLines(t, rig.logged.String()[mark:])
		bID := rig.gates.id(raceB)
		rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
		installation := causeWant{dependencyCommitPulls, map[string]any{"repo": parityRepo, "commit": unheadedCommit}, ""}
		history := causeWant{dependencyHistory, map[string]any{"repo": parityRepo, "number": float64(62)}, ""}
		for _, want := range []causeWant{installation, history} {
			word := "installed"
			if want.dependency == dependencyHistory {
				word = "502"
			}
			wantEarlier(t, lines, bID, want, earlierAt(aID, rig.clock.now(), word))
			wantCauseOnceFor(t, lines, bID, want, "k1")
		}
		all := logtest.JSONLines(t, rig.logged.String())
		wantOwnCause(t, all, aID, history)
		wantCauseOnceFor(t, all, aID, history, "k1")
		asked := rig.github.since(before)
		wantAsked(t, asked, pulls, 0)
		wantAsked(t, asked, messagesKey(parityRepo, 62), 0)
	})
}

func TestAFreshIncompleteHistoryKeepsAnOlderIncompleteParentsCause(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	for _, resolved := range []bool{false, true} {
		t.Run(fmt.Sprintf("stored-parent-resolved=%t", resolved), func(t *testing.T) {
			forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
				rig := newDiagnosticsRig(t, appKey, "MIXHIST", nil)
				rig.upload(t, parityBeforeMergeCheck)
				rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
				database := rig.stack.rig.database
				storeUnprovenParentHead(t, database, 22415, unheadedCommit, rig.issue)
				olderAt := rig.clock.now().Add(-time.Hour).Truncate(time.Microsecond)
				const olderBy, olderCause = "the older parent's read", "the parent's history answered 502"
				if _, err := database.Pool.Exec(t.Context(), `update pull_request_heads
					set issue_key = null, attribution_complete = false, attribution_incomplete_by = $3,
					    attribution_incomplete_cause = $4, attribution_incomplete_at = $5
					where repo = $1 and number = $2`, parityParentRepo, 22415, olderBy, olderCause, olderAt); err != nil {
					t.Fatal(err)
				}
				if resolved {
					rig.served.resultsClaiming = func(ctx context.Context, repo, sha string) {
						if repo != parityRepo || sha != unheadedCommit {
							return
						}
						if _, err := database.Pool.Exec(ctx, `update pull_request_heads
							set attribution_complete = true, attribution_source = 'branch'
							where repo = $1 and number = 22415 and head_sha = $2`, parityParentRepo, unheadedCommit); err != nil {
							t.Error(err)
						}
					}
				}
				rig.namesUnattributedPull()
				rig.github.answer(messagesKey(parityRepo, 62), discoveryBadGateway)
				rig.github.answer(parityInstallation+" of "+parityParentRepo, discoveryServerError)
				read, id, lines := rig.readLogged(t, caller, "the read with a fresh failure beside an older incomplete parent")
				rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
				fresh := causeWant{dependencyHistory, map[string]any{"repo": parityRepo, "number": float64(62)}, "502"}
				stored := causeWant{dependencyStoredHeads, map[string]any{"repo": parityParentRepo, "number": float64(22415), "commit": unheadedCommit}, ""}
				wantOwnCause(t, lines, id, fresh)
				wantCauseOnceFor(t, lines, id, fresh, "k1")
				if resolved {
					if causes := causeLines(lines, id, stored); len(causes) != 0 {
						t.Errorf("the resolved parent still contributes causes %v, want none", causes)
					}
				} else {
					wantEarlier(t, lines, id, stored, earlierAt(olderBy, olderAt, olderCause))
					wantCauseOnceFor(t, lines, id, stored, "k1")
				}
			})
		})
	}
}

func TestAStoredIncompleteHistoryWhoseStoreFailsReleasesTheClaim(t *testing.T) {
	t.Parallel()
	row := commitPullsCut{name: "a nondeadline at-head history failure beside a failed store", project: "STOREHIST", refused: 62}
	row.plant = func(rig *diagnosticsRig) string {
		rig.namesUnattributedPull()
		rig.github.answer(messagesKey(parityRepo, 62), discoveryServerError)
		return ""
	}
	row.wants = []causeWant{
		{dependencyHistory, map[string]any{"repo": parityRepo, "number": float64(62)}, "500"},
		{dependencyStore, map[string]any{"repo": parityRepo, "commit": unheadedCommit}, "this test refuses the write of pull request 62"},
	}
	cutCommitPullsAsks(t, []commitPullsCut{row})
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
//
//nolint:paralleltest // its reads keep 32 of the pool's calls in flight, and each call's fetch takes a connection of the server's shared pool (store's shared pool) for its statements and the rate-limit ledger's read, more than one slot of the test connection budget (testdb.SlotConnections). A serial test holds every test slot its binary took.
func TestOverlappingCutReadsLeaveAThirdReadItsPoolCall(t *testing.T) {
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
