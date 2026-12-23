package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// detailReach reads one issue's detail and answers its reach as reachText writes it.
func detailReach(t *testing.T, handler http.Handler, key string) string {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%s", key, response.Code, response.Body.String())
	}
	issue := decodeBody[routedIssue](t, response)
	return reachText(issue.RouteStatus, issue.RouteHolder)
}

// sreReach judges the route role:sre against roster, as reachText writes it.
func sreReach(roster routeRoster) string {
	route := "role:sre"
	reach := roster.reach(&route)
	return reachText(reach.RouteStatus, reach.RouteHolder)
}

// readRoster is served's readRouteRoster for a read whose database answers: a failed read of the
// stored answer fails the test. It reports with Errorf, so a read on a goroutine of its own may
// use it.
func readRoster(t *testing.T, served *server, ctx context.Context) routeRoster {
	t.Helper()
	roster, err := served.readRouteRoster(ctx)
	if err != nil {
		t.Errorf("read the route roster: %v", err)
	}
	return roster
}

// rosterTestStart is where the fake clock of a roster test that moves it starts: a fixed moment,
// since nothing these tests judge reads the server's clock, only the deadlines armed on it.
var rosterTestStart = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

// heldRosterServer is a test server on a database of its own whose listener's GET /v1/sessions
// lists ses-sre holding sre, but only once release is called: until then every call waits, so a
// test can hold one fetch open while other reads arrive. calls counts the requests that reached
// it. The server's clock stands still (clocktest.Held), so neither the fetch's bound nor the
// listener client's window ends a held call, and an answer serves past the run (pastTheRun):
// however long a loaded machine takes to release the fetch, it reads no timeout as unknown and no
// expiry calls again.
func heldRosterServer(t *testing.T) (served *server, calls *atomic.Int32, release func()) {
	t.Helper()
	return heldRosterServerOn(t, testServerOptions{clock: clocktest.Held()})
}

// heldRosterServerOn is heldRosterServer built from options, whose envoyURL it sets to the held
// listener's: options names the server's clock, a fake a test moves to the fetch's bound to end a
// held call or one that stands still, and the lifetime the server runs on. An answer serves past
// the run, as heldRosterServer's does.
func heldRosterServerOn(t *testing.T, options testServerOptions) (served *server, calls *atomic.Int32, release func()) {
	t.Helper()
	options.envoyURL, calls, release = heldRosterListener(t)
	_, _, _, served = newRegisteredTestServer(t, options)
	served.rosters.ttl = pastTheRun
	return served, calls, release
}

// heldRosterMux mounts a server on mux over deps whose listener holds its calls as
// heldRosterServer's does (heldRosterListener), setting deps' Envoy to that listener's client:
// deps carries the Store the stored answer is read from, and a test that serves requests through
// mux gives it an Identity too. The server and the client run on a clock that stands still
// (clocktest.Held), which it sets as deps' Clock, so no window or bound ends a held call, and an
// answer serves past the run (pastTheRun), as heldRosterServer's does.
func heldRosterMux(t *testing.T, mux *http.ServeMux, deps Deps) (served *server, calls *atomic.Int32, release func()) {
	t.Helper()
	listenerURL, calls, release := heldRosterListener(t)
	deps.Clock = clocktest.Held()
	deps.Envoy = envoy.New(listenerURL, envoy.WithClock(deps.Clock))
	served = register(mux, t.Context(), deps)
	served.rosters.ttl = pastTheRun
	return served, calls, release
}

// heldRosterListener is the listener heldRosterServer and heldRosterMux ask: its GET
// /v1/sessions lists ses-sre holding sre once release is called, calls counting the requests that
// reached it.
func heldRosterListener(t *testing.T) (url string, calls *atomic.Int32, release func()) {
	t.Helper()
	calls = &atomic.Int32{}
	gate := make(chan struct{})
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		calls.Add(1)
		<-gate
		_, _ = w.Write([]byte(`[{"session_id":"ses-sre","title":"worker","roles":["sre"]}]`))
	}))
	var once sync.Once
	release = func() { once.Do(func() { close(gate) }) }
	// Release before the close, which waits for every request in flight to finish.
	testcleanup.Add(t, listener.Close)
	testcleanup.Add(t, release)
	return listener.URL, calls, release
}

// awaitCalls waits until the listener has seen want calls. Its one bound is the test binary's
// deadline (testwait.Until), and its failure names the calls the listener last saw.
func awaitCalls(t *testing.T, calls *atomic.Int32, want int32) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the listener to see %d calls (the calls it saw)", want), func() (int32, bool) {
		seen := calls.Load()
		return seen, seen >= want
	})
}

// awaitRosterWaits waits until want reads of served wait on its fetch in flight
// (rosterCache.waiting): each found the stored answer stale and took the one fetch rather than
// start its own. A read that started its own while the listener holds the first call shows as a
// second call, after which the wait could never hold, so the wait then fails at once naming the
// calls.
func awaitRosterWaits(t *testing.T, served *server, calls *atomic.Int32, want int32) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d reads to wait on the fetch in flight (the reads waiting)", want), func() (int32, bool) {
		if seen := calls.Load(); seen > 1 {
			t.Fatalf("the listener saw %d calls while it held the first, want 1: a read started a fetch of its own rather than wait on the one in flight", seen)
		}
		waiting := served.rosters.waiting.Load()
		return waiting, waiting == want
	})
}

// storedRosterTimes reads the stored listener answer's sent_at and expires_at, both on the
// database's clock: the moment the fetch that stored it counts as sent (the database's now() on
// the read that found the row stale, before the call) and the moment it stops serving reads.
func storedRosterTimes(t *testing.T, served *server) (sent, expires time.Time) {
	t.Helper()
	if err := served.deps.Store.Pool.QueryRow(context.Background(), `select sent_at, expires_at from route_roster`).Scan(&sent, &expires); err != nil {
		t.Fatalf("read the stored listener answer: %v", err)
	}
	return sent, expires
}

// expireStoredRoster moves the stored listener answer's expiry a second into the database's past,
// which is what a read finds once the answer's window has run out. The window is judged on the
// database's clock, so that every process agrees, and no clock of the server's reaches it: a test
// that needs the window passed writes so on the row rather than waiting the window out.
func expireStoredRoster(t *testing.T, served *server) {
	t.Helper()
	if _, err := served.deps.Store.Pool.Exec(context.Background(), `update route_roster set expires_at = now() - interval '1 second'`); err != nil {
		t.Fatalf("expire the stored listener answer: %v", err)
	}
}

// The deployment's TTLs are the ones the route_status comment promises: an answer serves five
// seconds, a listener that did not answer is left alone for five as well, and a fetch is bounded
// by routeRosterTimeout's two seconds, no test's override. It reads the server register mounts,
// the only one a deployment runs.
func TestTheDeploymentsRosterCacheKeepsAnAnswerAndASilenceFiveSeconds(t *testing.T) {
	t.Parallel()
	rosters := &register(http.NewServeMux(), t.Context(), Deps{}).rosters
	if rosters.ttl != 5*time.Second || rosters.silenceTTL != 5*time.Second {
		t.Fatalf("the server a deployment runs keeps an answer %s and a silence %s, want 5s and 5s", rosters.ttl, rosters.silenceTTL)
	}
	if rosters.timeout != 0 || routeRosterTimeout != 2*time.Second {
		t.Fatalf("the server a deployment runs bounds a fetch by %s over routeRosterTimeout %s, want no override of 2s", rosters.timeout, routeRosterTimeout)
	}
}

// Two reads inside the TTL make one listener call, and the second reads the first's answer
// even though the listener's own answer has changed since: a route_status as old as the TTL is
// the contract.
func TestTwoIssueReadsWithinTheTTLMakeOneListenerCall(t *testing.T) {
	t.Parallel()
	roster := &fakeRoster{}
	roster.set("ses-sre", "sre")
	handler, _, served := cachedRouteStatusServer(t, roster)
	// Past the run (pastTheRun), not the deployment's five seconds, which the database judges on
	// its own clock, so the second read is inside it however slow the machine; the deployment's
	// own value is TestTheDeploymentsRosterCacheKeepsAnAnswerAndASilenceFiveSeconds's.
	served.rosters.ttl = pastTheRun
	key := routedIssueKey(t, handler, "role:sre")
	before := roster.lookups.Load()

	if got := detailReach(t, handler, key); got != "live ses-sre" {
		t.Fatalf("first read: %s, want live ses-sre", got)
	}
	roster.end("ses-sre")
	if got := detailReach(t, handler, key); got != "live ses-sre" {
		t.Fatalf("second read inside the TTL: %s, want the cached live ses-sre", got)
	}
	if calls := roster.lookups.Load() - before; calls != 1 {
		t.Fatalf("two reads inside the TTL made %d listener calls, want 1", calls)
	}
}

// A read after the TTL asks the listener again and reads its new answer. The answer is stored for
// the answered TTL from its send, which the stored row shows, so a cache that kept an answered
// roster for the silence TTL, the deployment's five seconds here, fails too. The TTL is past the
// run, and the test moves the row past its expiry, which the database judges on its own clock,
// rather than waiting the TTL out.
func TestAnIssueReadAfterTheTTLAsksTheListenerAgain(t *testing.T) {
	t.Parallel()
	roster := &fakeRoster{}
	roster.set("ses-sre", "sre")
	handler, _, served := cachedRouteStatusServer(t, roster)
	served.rosters.ttl = pastTheRun
	key := routedIssueKey(t, handler, "role:sre")
	before := roster.lookups.Load()

	if got := detailReach(t, handler, key); got != "live ses-sre" {
		t.Fatalf("first read: %s, want live ses-sre", got)
	}
	if sent, expires := storedRosterTimes(t, served); expires.Sub(sent) != served.rosters.ttl {
		t.Fatalf("the answer is stored for %s from its send, want the answered TTL %s, not the silence TTL %s",
			expires.Sub(sent), served.rosters.ttl, served.rosters.silenceTTL)
	}
	roster.end("ses-sre")
	expireStoredRoster(t, served)
	if got := detailReach(t, handler, key); got != "no_holder null" {
		t.Fatalf("read after the TTL: %s, want no_holder null", got)
	}
	if calls := roster.lookups.Load() - before; calls != 2 {
		t.Fatalf("two reads a TTL apart made %d listener calls, want 2", calls)
	}
}

// A listener that fails is asked once within the silence window, and every read in it answers
// as an unreachable listener always has: unknown on the detail, 503 for a judged filter. The
// answered-roster TTL is zero here, so a cache that held a failure for that TTL would ask again.
func TestAFailingListenerIsAskedOnceWithinTheSilenceWindow(t *testing.T) {
	t.Parallel()
	roster := &fakeRoster{}
	roster.down.Store(true)
	handler, _, served := cachedRouteStatusServer(t, roster)
	// Past the run (pastTheRun), not the deployment's five seconds, which the database judges on
	// its own clock, so a slow machine's three reads stay inside it; the deployment's own value is
	// TestTheDeploymentsRosterCacheKeepsAnAnswerAndASilenceFiveSeconds's.
	served.rosters.ttl, served.rosters.silenceTTL = 0, pastTheRun
	key := routedIssueKey(t, handler, "role:sre")
	before := roster.lookups.Load()

	for read := 1; read <= 2; read++ {
		if got := detailReach(t, handler, key); got != "unknown null" {
			t.Fatalf("read %d with the listener down: %s, want unknown null", read, got)
		}
	}
	blind := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=TEST&route_status=no_holder", nil, "alice")
	if blind.Code != http.StatusServiceUnavailable {
		t.Fatalf("route_status=no_holder with the listener down: status=%d body=%s, want 503", blind.Code, blind.Body.String())
	}
	if calls := roster.lookups.Load() - before; calls != 1 {
		t.Fatalf("three reads with the listener down made %d listener calls, want 1", calls)
	}
}

// A cached failure lasts only its silence window: once it has passed, a read asks the listener
// again and reads its answer. The failure is stored for its window of a minute from when it was
// known, which the stored row shows, and not for the answered TTL, which is past the run: a cache
// that held a failure for that TTL, or for ever, stores a window at least that long. The test then
// moves the row past its expiry, which the database judges on its own clock, rather than waiting
// the window out.
func TestAListenerThatFailedIsAskedAgainOnceItsSilenceWindowPasses(t *testing.T) {
	t.Parallel()
	roster := &fakeRoster{}
	roster.down.Store(true)
	handler, _, served := cachedRouteStatusServer(t, roster)
	served.rosters.ttl, served.rosters.silenceTTL = pastTheRun, time.Minute
	key := routedIssueKey(t, handler, "role:sre")
	before := roster.lookups.Load()

	if got := detailReach(t, handler, key); got != "unknown null" {
		t.Fatalf("read with the listener down: %s, want unknown null", got)
	}
	sent, expires := storedRosterTimes(t, served)
	if window := expires.Sub(sent); window < served.rosters.silenceTTL || window >= served.rosters.ttl {
		t.Fatalf("the failure is stored for %s from its send, want its %s silence window from when it was known, shorter than the %s answered TTL",
			window, served.rosters.silenceTTL, served.rosters.ttl)
	}
	roster.down.Store(false)
	roster.set("ses-sre", "sre")
	expireStoredRoster(t, served)
	if got := detailReach(t, handler, key); got != "live ses-sre" {
		t.Fatalf("read after the silence window: %s, want live ses-sre", got)
	}
	if calls := roster.lookups.Load() - before; calls != 2 {
		t.Fatalf("two reads a silence window apart made %d listener calls, want 2", calls)
	}
}

// A listener that does not answer holds a fetch only for the fetch's own bound, and the reads
// after it read unknown at once without asking again. The bound, routeRosterTimeout, is armed on
// the server's clock, a fake the test moves to it once the call has reached the listener: a fetch
// with no bound of its own on that clock arms nothing there, and the wait for that arm fails. The
// listener client's window runs on the same clock and ends later, CallWindow from the call's
// start, so the move ends the call by the fetch's bound alone, and the error says which ended it:
// either end says "context deadline exceeded", and a call the window ended also names
// envoy.ErrCallWindow, which the client adds only when its caller's context had not ended (a
// read's error carries its cause as text). Whether a later read asked again is read off the
// stored answer: a read that asked would have stored a silence of its own, sent later. Such a read
// would first wait on a call the held listener never answers, under a bound on a clock that no
// longer moves, so the later read runs inside the shared wait, which then fails it by name.
func TestAListenerThatDoesNotAnswerHoldsAReadOnlyForTheFetchBound(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(rosterTestStart)
	served, calls, _ := heldRosterServerOn(t, testServerOptions{clock: fake})
	// Past the run (pastTheRun), so the second read below is inside the silence however slow the
	// machine.
	served.rosters.silenceTTL = pastTheRun
	bound := rosterTestStart.Add(routeRosterTimeout)

	answer := make(chan routeRoster, 1)
	go func() { answer <- readRoster(t, served, context.Background()) }()
	fake.AwaitArmedAt(t, "the fetch's bound", bound)
	// The bound is armed before the call leaves, so the clock moves only once the call has reached
	// the listener: moved sooner, it would end the fetch before the call was made.
	awaitCalls(t, calls, 1)
	fake.Set(bound)
	roster := testwait.Receive(t, "the first read's answer once its fetch's bound ran out", answer)
	if roster.answered {
		t.Fatal("a read answered a roster though the listener never answered")
	}
	if roster.err == nil || !strings.Contains(roster.err.Error(), context.DeadlineExceeded.Error()) || strings.Contains(roster.err.Error(), envoy.ErrCallWindow.Error()) {
		t.Fatalf("the first read's fetch ended with %v, want its own %s bound's %v, not the listener client's window (%v)", roster.err, routeRosterTimeout, context.DeadlineExceeded, envoy.ErrCallWindow)
	}
	sent, _ := storedRosterTimes(t, served)
	var second routeRoster
	testwait.Returns(t, "a read inside the silence window to answer from the stored silence", func() {
		second = readRoster(t, served, context.Background())
	})
	if second.answered {
		t.Fatal("a read inside the silence window answered a roster")
	}
	if again, _ := storedRosterTimes(t, served); !again.Equal(sent) {
		t.Fatalf("a read inside the silence window asked the listener again: the stored answer was sent at %s, after the first read's silence sent at %s", again, sent)
	}
}

// An answer's TTL counts from the moment its call was sent, so a slow listener cannot stretch the
// age of the answers a read is served past the TTL. The listener holds the call until the test has
// read the database's clock past the send (sent_at, the database's now() on the read that found
// the row stale, before the call), and the answer is still stored expiring exactly the TTL after
// that send; a TTL counted from the answer would expire at least that much later. Once the answer
// has expired, by the database's clock it expires on, a read asks again: the test moves the row
// past its expiry rather than waiting the TTL out.
func TestAnAnswersTTLCountsFromWhenItsCallWasSent(t *testing.T) {
	t.Parallel()
	served, calls, release := heldRosterServer(t)
	answer := make(chan routeRoster, 1)
	go func() { answer <- readRoster(t, served, context.Background()) }()
	awaitCalls(t, calls, 1)
	held := databaseNow(t, served.deps.Store.Pool)
	release()
	if !testwait.Receive(t, "the first read's answer once the listener was released", answer).answered {
		t.Fatal("the first read did not answer")
	}
	sent, expires := storedRosterTimes(t, served)
	if !held.After(sent) {
		t.Fatalf("the database's clock read while the listener held the call (%s) is not past the call's send (%s), so a TTL counted from the answer could not be told from one counted from the send", held, sent)
	}
	if expires.Sub(sent) != served.rosters.ttl {
		t.Fatalf("the answer expires %s after its call was sent (at %s), want the %s TTL: the TTL must count from when the call was sent", expires.Sub(sent), sent, served.rosters.ttl)
	}
	expireStoredRoster(t, served)
	_ = readRoster(t, served, context.Background())
	if got := calls.Load(); got != 2 {
		t.Fatalf("a read once the answer's TTL had run out made %d listener calls in all, want 2", got)
	}
}

// A failure's window counts from the moment the failure is known, so a listener that hangs is left
// alone for the whole window after its call times out, not from when that call was sent. The
// fetch's bound runs on the server's clock, a fake the test moves to the bound only once the call
// has reached the listener and the test has read the database's clock past the send: the failure
// is known after that reading, so the stored silence expires at least the window past it, where a
// window counted from the send would expire before. And a read inside the window asks the listener
// nothing: the window is past the run, so that read is inside it however slow the machine, and
// the stored answer, still the first read's silence, says the read made no fetch of its own. A
// read that made one would wait on a call the held listener never answers, under a bound on a
// clock that no longer moves, so that read runs inside the shared wait, which then fails it by
// name.
func TestAFailuresWindowCountsFromWhenTheFailureIsKnown(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(rosterTestStart)
	served, calls, _ := heldRosterServerOn(t, testServerOptions{clock: fake})
	served.rosters.silenceTTL = pastTheRun
	bound := rosterTestStart.Add(routeRosterTimeout)

	answer := make(chan routeRoster, 1)
	go func() { answer <- readRoster(t, served, context.Background()) }()
	fake.AwaitArmedAt(t, "the fetch's bound", bound)
	awaitCalls(t, calls, 1)
	held := databaseNow(t, served.deps.Store.Pool)
	fake.Set(bound)
	if testwait.Receive(t, "the first read's answer once its fetch's bound ran out", answer).answered {
		t.Fatal("a listener that hangs answered")
	}
	sent, expires := storedRosterTimes(t, served)
	if !held.After(sent) {
		t.Fatalf("the database's clock read while the listener held the call (%s) is not past the call's send (%s), so a window counted from the failure could not be told from one counted from the send", held, sent)
	}
	if want := held.Add(served.rosters.silenceTTL); expires.Before(want) {
		t.Fatalf("the silence expires at %s, %s after its call was sent, want at least the %s window past %s, the database's clock while the listener still held the call: the window must count from when the call timed out",
			expires, expires.Sub(sent), served.rosters.silenceTTL, held)
	}
	var second routeRoster
	testwait.Returns(t, "a read inside the silence window to answer from the stored silence", func() {
		second = readRoster(t, served, context.Background())
	})
	if second.answered {
		t.Fatal("a read inside the silence window answered a roster")
	}
	if got := calls.Load(); got > 1 {
		t.Fatalf("two reads, the second inside the silence window, made %d listener calls in all, want at most the first read's 1", got)
	}
	if again, _ := storedRosterTimes(t, served); !again.Equal(sent) {
		t.Fatalf("a read inside the silence window asked the listener again: the stored answer was sent at %s, after the first read's silence sent at %s", again, sent)
	}
}

// A shutdown ends a fetch in flight: it runs on the server's lifetime, so a read waiting on a
// listener that hangs returns unknown once the lifetime ends. The server's clock stands still, so
// neither the fetch's bound nor the client's window can end that call instead. What ended the
// fetch is in the answer's error: the lifetime's cancel, where the fetch's bound or the client's
// window would each read as a deadline.
func TestAShutdownEndsAFetchInFlight(t *testing.T) {
	t.Parallel()
	lifetime, shutdown := context.WithCancel(t.Context())
	defer shutdown()
	served, calls, _ := heldRosterServerOn(t, testServerOptions{clock: clocktest.Held(), lifetime: lifetime})
	answer := make(chan routeRoster, 1)
	go func() { answer <- readRoster(t, served, context.Background()) }()
	awaitCalls(t, calls, 1)
	shutdown()
	roster := testwait.Receive(t, "the answer of a read waiting on a listener that hangs, once the shutdown began", answer)
	if roster.answered {
		t.Fatal("a read answered a roster after the shutdown")
	}
	if roster.err == nil || !strings.Contains(roster.err.Error(), context.Canceled.Error()) {
		t.Fatalf("the read's fetch ended with %v, want the shutdown's %v: a fetch the shutdown did not end ran out of a bound instead", roster.err, context.Canceled)
	}
}

// Reads that miss a cold cache together share one listener call: each waits for the one fetch
// rather than starting its own. The listener holds that call until every read waits on the fetch
// (rosterCache.waiting), which a read that had not joined yet would not: it would read the stored
// answer after the release and pass the count with no fetch shared. A cache without a shared fetch
// has a second read call the listener while the first call is held, which fails that wait at once,
// and the count of calls once all have answered.
func TestConcurrentReadsOnAColdCacheMakeOneListenerCall(t *testing.T) {
	t.Parallel()
	served, calls, release := heldRosterServer(t)
	const readers = 16
	results := make([]routeRoster, readers)
	var done sync.WaitGroup
	done.Add(readers)
	for index := range readers {
		go func() {
			defer done.Done()
			results[index] = readRoster(t, served, context.Background())
		}()
	}
	awaitCalls(t, calls, 1)
	awaitRosterWaits(t, served, calls, readers)
	release()
	testwait.Returns(t, fmt.Sprintf("the %d reads to answer once the listener answered its one call", readers), done.Wait)
	if got := calls.Load(); got != 1 {
		t.Fatalf("%d concurrent reads on a cold cache made %d listener calls, want 1", readers, got)
	}
	for index, roster := range results {
		if got := sreReach(roster); got != "live ses-sre" {
			t.Fatalf("reader %d read %s, want the shared answer live ses-sre", index, got)
		}
	}
}

// A read whose request ends while it waits on the shared fetch returns at once, reading the
// route as unknown, whether it started that fetch or joined it; the fetch runs on for the other
// readers, and its answer is the one the cache keeps. The server's clock stands still and an
// answer serves past the run (heldRosterServer), so no bound ends the held fetch and the last
// read takes its answer however slow the machine.
func TestAReadWhoseRequestEndsWhileItWaitsReturnsPromptly(t *testing.T) {
	t.Parallel()
	served, calls, release := heldRosterServer(t)
	read := func(ctx context.Context) <-chan routeRoster {
		answer := make(chan routeRoster, 1)
		go func() {
			roster, _ := served.readRouteRoster(ctx)
			answer <- roster
		}()
		return answer
	}
	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	leader := read(leaderCtx)
	awaitCalls(t, calls, 1)
	joinerCtx, cancelJoiner := context.WithCancel(context.Background())
	joiner := read(joinerCtx)
	patient := read(context.Background())
	// All three wait on the one fetch before either request ends, so the joiner's request ends
	// while it waits on a fetch it joined, not before its read of the stored answer.
	awaitRosterWaits(t, served, calls, 3)

	cancelLeader()
	cancelJoiner()
	for name, answer := range map[string]<-chan routeRoster{"the read that started the fetch": leader, "a read that joined it": joiner} {
		if roster := testwait.Receive(t, "the answer of "+name+" once its request ended", answer); roster.answered {
			t.Fatalf("%s answered a roster though the listener has not answered yet", name)
		}
	}
	// Each returned while the shared fetch was still in flight, held at the listener until
	// release: a read that waited for the fetch rather than for its own request could return only
	// once the fetch had ended.
	served.rosters.mu.Lock()
	inFlight := served.rosters.fetch != nil
	served.rosters.mu.Unlock()
	if !inFlight {
		t.Fatal("the reads whose requests ended returned only once the shared fetch had ended, not when their requests did")
	}
	select {
	case <-patient:
		t.Fatal("a read whose request is still open returned before the listener answered")
	default:
	}

	release()
	if got := sreReach(testwait.Receive(t, "the answer of the read that waited, once the listener answered", patient)); got != "live ses-sre" {
		t.Fatalf("the read that waited read %s, want live ses-sre", got)
	}
	if got := sreReach(readRoster(t, served, context.Background())); got != "live ses-sre" {
		t.Fatalf("the cached answer reads %s, want live ses-sre: the fetch whose starter left must still fill the cache", got)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("four reads made %d listener calls, want 1", got)
	}
}

// The times of the tests of a fetch a read starts ahead of an expiry, each past the run
// (pastTheRun) so that no read races a window a loaded machine could outlast. An answer is stored
// for aheadTTL, half of which bounds the lead; a last fetch of aheadFetch makes the lead twice
// that, under the bound, so the lead is the fetch's own; a stored answer due to expire in
// withinTheLead is inside it, and one due in outsideTheLead is outside it, though inside the bound
// a lead of half the TTL would reach.
const (
	aheadTTL       = 8 * pastTheRun
	aheadFetch     = pastTheRun
	withinTheLead  = pastTheRun
	outsideTheLead = 3 * pastTheRun
)

// seedStoredAnswer stores an answer listing ses-old holding sre as a fetch sent at the database's
// now() stores one (storeRouteRoster), under served's answered TTL, and moves its expiry to left
// past that clock (storedRosterExpiresIn). No fetch of served made it, so served's last fetch
// (rosterCache.took) is as it was.
func seedStoredAnswer(t *testing.T, served *server, left time.Duration) {
	t.Helper()
	sent := databaseNow(t, served.deps.Store.Pool)
	old := buildRouteRoster([]envoy.Session{{SessionID: "ses-old", Title: "worker", Roles: []string{"sre"}, State: envoy.StateLive}})
	if stored := served.storeRouteRoster(context.Background(), sent, old); !stored.answered || !stored.sent.Equal(sent) {
		t.Fatalf("store the seeded answer: the store answered a roster sent at %s (answered %t), want the answer sent at %s", stored.sent, stored.answered, sent)
	}
	storedRosterExpiresIn(t, served, left)
}

// storedRosterExpiresIn moves the stored listener answer's expiry to left past the database's
// now(), as expireStoredRoster moves it into the past: the row is fresh for left more on the clock
// its window is judged on.
func storedRosterExpiresIn(t *testing.T, served *server, left time.Duration) {
	t.Helper()
	tag, err := served.deps.Store.Pool.Exec(context.Background(), `update route_roster set expires_at = now() + make_interval(secs => $1::float8)`, left.Seconds())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("move the stored listener answer's expiry %s past the database's clock: %d rows (%v), want the one stored row", left, tag.RowsAffected(), err)
	}
}

// storedRosterAnswer reads whether the stored listener answer is an answer rather than a silence,
// and its sent_at.
func storedRosterAnswer(t *testing.T, served *server) (answered bool, sent time.Time) {
	t.Helper()
	if err := served.deps.Store.Pool.QueryRow(context.Background(), `select answered, sent_at from route_roster`).Scan(&answered, &sent); err != nil {
		t.Fatalf("read the stored listener answer: %v", err)
	}
	return answered, sent
}

// setLastFetch sets how long served's last fetch took (rosterCache.took), as a fetch that ran
// that long leaves it: the lead is twice it, at most half the answered TTL.
func setLastFetch(served *server, took time.Duration) {
	served.rosters.mu.Lock()
	defer served.rosters.mu.Unlock()
	served.rosters.took = took
}

// rosterFetchInFlight is served's fetch in flight, nil when none is.
func rosterFetchInFlight(served *server) *rosterFetch {
	served.rosters.mu.Lock()
	defer served.rosters.mu.Unlock()
	return served.rosters.fetch
}

// A read of a fresh answer due to expire within the lead answers that answer at once and starts
// the next fetch: it returns while the listener still holds that fetch's call, and the listener
// saw that one call. The lead is twice the last fetch, which the test sets as a fetch of
// aheadFetch leaves it. The fetch counts as sent at the database's clock that read saw, before
// the call: the next answer's sent_at lies between the database's clock just before that read
// and just after it returned, and not at a later moment, such as when the listener answered. Once
// the listener answers, the next read answers the new answer with no other call. The server's
// clock stands still (heldRosterServer), so no bound ends the held call.
func TestAReadOfAnAnswerDueToExpireWithinTheLeadAnswersItAtOnceAndFetchesTheNext(t *testing.T) {
	t.Parallel()
	served, calls, release := heldRosterServer(t)
	served.rosters.ttl = aheadTTL
	seedStoredAnswer(t, served, withinTheLead)
	setLastFetch(served, aheadFetch)

	before := databaseNow(t, served.deps.Store.Pool)
	var first routeRoster
	testwait.Returns(t, "a read of an answer due to expire within the lead to answer while the listener holds the fetch it started", func() {
		first = readRoster(t, served, context.Background())
	})
	after := databaseNow(t, served.deps.Store.Pool)
	if got := sreReach(first); got != "live ses-old" {
		t.Fatalf("the read within the lead read %s, want the stored answer's live ses-old", got)
	}
	awaitCalls(t, calls, 1)
	fetch := rosterFetchInFlight(served)
	if fetch == nil {
		t.Fatal("no fetch is in flight while the listener holds a call, want the one the read within the lead started")
	}
	release()
	testwait.Receive(t, "the fetch the read within the lead started to end once the listener answered", fetch.done)
	if sent, _ := storedRosterTimes(t, served); sent.Before(before) || sent.After(after) {
		t.Fatalf("the next answer was sent at %s, want the database's clock the read within the lead saw, between %s and %s", sent, before, after)
	}
	if got := sreReach(readRoster(t, served, context.Background())); got != "live ses-sre" {
		t.Fatalf("the read after the fetch ahead read %s, want its answer's live ses-sre", got)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("the listener saw %d calls, want the fetch ahead's 1", got)
	}
}

// A read of a fresh answer due to expire outside the lead starts no fetch: the listener holds
// every call, so a fetch it started would still be in flight, and the listener sees none. The
// answer is due outside the lead of twice the last fetch, though within half the TTL.
func TestAReadOfAnAnswerDueToExpireOutsideTheLeadStartsNoFetch(t *testing.T) {
	t.Parallel()
	served, calls, _ := heldRosterServer(t)
	served.rosters.ttl = aheadTTL
	seedStoredAnswer(t, served, outsideTheLead)
	setLastFetch(served, aheadFetch)

	var read routeRoster
	testwait.Returns(t, "a read of an answer due to expire outside the lead to answer", func() {
		read = readRoster(t, served, context.Background())
	})
	if got := sreReach(read); got != "live ses-old" {
		t.Fatalf("the read outside the lead read %s, want the stored answer's live ses-old", got)
	}
	if rosterFetchInFlight(served) != nil {
		t.Fatal("a read of an answer due to expire outside the lead started a fetch")
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("a read of an answer due to expire outside the lead made %d listener calls, want 0", got)
	}
}

// A process that has made no fetch yet has a lead of zero, so a read of a fresh answer starts no
// fetch however soon that answer expires: here within half the TTL, which bounds the lead, and
// within the lead a fetch of aheadFetch would leave. The answer was stored as another process's
// fetch stores one.
func TestAProcessThatHasMadeNoFetchStartsNoneAheadOfAnExpiry(t *testing.T) {
	t.Parallel()
	served, calls, _ := heldRosterServer(t)
	served.rosters.ttl = aheadTTL
	seedStoredAnswer(t, served, withinTheLead)

	var read routeRoster
	testwait.Returns(t, "a read of a fresh answer on a process that has made no fetch to answer", func() {
		read = readRoster(t, served, context.Background())
	})
	if got := sreReach(read); got != "live ses-old" {
		t.Fatalf("the read read %s, want the stored answer's live ses-old", got)
	}
	if rosterFetchInFlight(served) != nil {
		t.Fatal("a process that has made no fetch started one ahead of an answer's expiry")
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("a process that has made no fetch made %d listener calls ahead of an answer's expiry, want 0", got)
	}
}

// A stored silence keeps its window: a read inside it answers the silence and starts no fetch,
// though the silence is due to end within the lead an answer would have.
func TestAStoredSilenceInsideItsWindowStartsNoFetchAhead(t *testing.T) {
	t.Parallel()
	served, calls, _ := heldRosterServer(t)
	served.rosters.ttl, served.rosters.silenceTTL = aheadTTL, aheadTTL
	sent := databaseNow(t, served.deps.Store.Pool)
	if stored := served.storeRouteRoster(context.Background(), sent, routeRoster{reason: model.RouteReasonUnreachable, err: errListenerSilence}); stored.answered || !stored.sent.Equal(sent) {
		t.Fatalf("store the seeded silence: the store answered a roster sent at %s (answered %t), want the silence sent at %s", stored.sent, stored.answered, sent)
	}
	storedRosterExpiresIn(t, served, withinTheLead)
	setLastFetch(served, aheadFetch)

	var read routeRoster
	testwait.Returns(t, "a read inside the silence window to answer", func() {
		read = readRoster(t, served, context.Background())
	})
	if read.answered {
		t.Fatal("a read inside the silence window answered a roster")
	}
	if rosterFetchInFlight(served) != nil {
		t.Fatal("a read of a stored silence started a fetch ahead of its window's end")
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("a read of a stored silence made %d listener calls ahead of its window's end, want 0", got)
	}
}

// An early fetch whose listener fails stores no silence while the answer it ran ahead of is fresh:
// the read that started it answers that answer, the row still holds it once the fetch has ended,
// and a later read inside its TTL answers it too and starts no second early fetch for it, though
// the lead still covers it. Once the answer has expired - the test moves the row past its expiry,
// which the database judges on its own clock - the next read's fetch stores the silence, and that
// read answers as a failing listener always has: an agents list answers 503 ENVOY_UNAVAILABLE
// carrying the fetch's error. Every fetch runs as a read worker, which the registered server
// counts, so a wait for none to run is a wait for each fetch a read started to have ended.
func TestAnEarlyFetchWhoseListenerFailsStoresNoSilenceWhileTheAnswerIsFresh(t *testing.T) {
	t.Parallel()
	roster := &fakeRoster{}
	roster.set("ses-sre", "sre")
	handler, _, served := cachedRouteStatusServer(t, roster)
	served.rosters.ttl, served.rosters.silenceTTL = aheadTTL, pastTheRun
	before := roster.lookups.Load()
	fetchesEnded := func(what string) { testwait.Returns(t, what, served.readWorkers.Wait) }

	if got := sreReach(readRoster(t, served, context.Background())); got != "live ses-sre" {
		t.Fatalf("first read: %s, want live ses-sre", got)
	}
	_, answerSent := storedRosterAnswer(t, served)
	storedRosterExpiresIn(t, served, withinTheLead)
	setLastFetch(served, aheadFetch)
	roster.down.Store(true)

	if got := sreReach(readRoster(t, served, context.Background())); got != "live ses-sre" {
		t.Fatalf("the read within the lead read %s, want the stored answer's live ses-sre", got)
	}
	fetchesEnded("the fetch the read within the lead started to end")
	if calls := roster.lookups.Load() - before; calls != 2 {
		t.Fatalf("the listener saw %d calls, want the first read's and the early fetch's 2", calls)
	}
	if answered, sent := storedRosterAnswer(t, served); !answered || !sent.Equal(answerSent) {
		t.Fatalf("after the early fetch failed the row holds answered=%t sent at %s, want the fresh answer sent at %s", answered, sent, answerSent)
	}

	// The early fetch kept its own run as the last fetch; the lead is set again to cover the answer.
	setLastFetch(served, aheadFetch)
	if got := sreReach(readRoster(t, served, context.Background())); got != "live ses-sre" {
		t.Fatalf("a read inside the TTL after the early fetch failed read %s, want the stored answer's live ses-sre", got)
	}
	fetchesEnded("any fetch the read inside the TTL started to end")
	if calls := roster.lookups.Load() - before; calls != 2 {
		t.Fatalf("the listener saw %d calls, want 2: a read started a second early fetch for the answer one already failed for", calls)
	}

	expireStoredRoster(t, served)
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/agents", nil, "alice")
	body := response.Body.String()
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(body, `"code":"ENVOY_UNAVAILABLE"`) ||
		!strings.Contains(body, "GET /v1/sessions returned 503") {
		t.Fatalf("an agents list once the answer expired: status %d: %s, want 503 ENVOY_UNAVAILABLE carrying the fetch's error", response.Code, body)
	}
	if calls := roster.lookups.Load() - before; calls != 3 {
		t.Fatalf("the listener saw %d calls, want 3: the read after the expiry fetches", calls)
	}
	if answered, sent := storedRosterAnswer(t, served); answered || !sent.After(answerSent) {
		t.Fatalf("after the read past the expiry the row holds answered=%t sent at %s, want a silence sent after the answer's %s", answered, sent, answerSent)
	}
}

// An early fetch whose call fails only after the answer it ran ahead of has expired stores no
// silence, whether the listener failed or was refilling: stored then, the silence would answer
// every read of every process for its whole window, past the run here, though the listener had
// recovered. The listener holds the early fetch's call while the test moves the stored answer past
// its expiry, as a slow listener or a slow store outlasts it, and a read that then finds the answer
// expired joins that fetch. Once the held call has failed, that read fetches again, as the first
// read after an expiry does, and answers the recovered listener's ses-sre, which the row then
// holds. A failure of an ordinary fetch is still stored: once that answer has expired too and the
// listener fails again, an agents list's fetch stores the silence, with its reason and the
// Retry-After the listener sent, and answers it, and the next list inside the silence window
// answers it again with no call. The server's clock stands still (clocktest.Held), so no bound ends
// the held call.
func TestAnEarlyFetchThatFailsAfterTheAnswerExpiredStoresNoSilence(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		fail func(http.ResponseWriter)
		// code, reason and retryAfter are the agents list's refusal of that failure, and the
		// reason and Retry-After its stored silence carries.
		code, reason, retryAfter string
	}{
		{
			name:   "a listener that fails",
			fail:   func(w http.ResponseWriter) { http.Error(w, "listener restarting", http.StatusServiceUnavailable) },
			code:   "ENVOY_UNAVAILABLE",
			reason: model.RouteReasonUnreachable,
		},
		{
			name:       "a listener that is refilling",
			fail:       func(w http.ResponseWriter) { answerListRefilling(w, "7") },
			code:       "ENVOY_REFILLING",
			reason:     model.RouteReasonRefilling,
			retryAfter: "7",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			var failing atomic.Bool
			gate := make(chan struct{})
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/sessions" {
					http.NotFound(w, r)
					return
				}
				if calls.Add(1) == 1 {
					<-gate
					row.fail(w)
					return
				}
				if failing.Load() {
					row.fail(w)
					return
				}
				_, _ = w.Write([]byte(`[{"session_id":"ses-sre","title":"worker","roles":["sre"]}]`))
			}))
			var once sync.Once
			release := func() { once.Do(func() { close(gate) }) }
			// Release before the close, which waits for every request in flight to finish.
			testcleanup.Add(t, listener.Close)
			testcleanup.Add(t, release)
			handler, _, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL, clock: clocktest.Held()})
			served.rosters.ttl, served.rosters.silenceTTL = aheadTTL, pastTheRun
			seedStoredAnswer(t, served, withinTheLead)
			setLastFetch(served, aheadFetch)
			_, answerSent := storedRosterAnswer(t, served)

			if got := sreReach(readRoster(t, served, context.Background())); got != "live ses-old" {
				t.Fatalf("the read within the lead read %s, want the stored answer's live ses-old", got)
			}
			awaitCalls(t, &calls, 1)
			if early := rosterFetchInFlight(served); early == nil || !early.ahead.Equal(answerSent) {
				t.Fatal("no early fetch for the stored answer is in flight while the listener holds a call, want the one the read within the lead started")
			}
			expireStoredRoster(t, served)
			joined := make(chan routeRoster, 1)
			go func() { joined <- readRoster(t, served, context.Background()) }()
			awaitRosterWaits(t, served, &calls, 1)
			release()
			if got := sreReach(testwait.Receive(t, "the read that joined the early fetch to answer", joined)); got != "live ses-sre" {
				t.Fatalf("the read that found the answer expired and joined the early fetch read %s once that fetch's call failed, want the recovered listener's live ses-sre", got)
			}
			if got := calls.Load(); got != 2 {
				t.Fatalf("the listener saw %d calls, want the early fetch's and the joined read's own fetch's 2", got)
			}
			recovered, recoveredSent := storedRosterAnswer(t, served)
			if !recovered || !recoveredSent.After(answerSent) {
				t.Fatalf("the row holds answered=%t sent at %s, want the recovered listener's answer sent after the expired one's %s", recovered, recoveredSent, answerSent)
			}

			failing.Store(true)
			expireStoredRoster(t, served)
			for _, when := range []string{"once the recovered answer expired", "inside the silence window that list stored"} {
				response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/agents", nil, "alice")
				if body := response.Body.String(); response.Code != http.StatusServiceUnavailable || !strings.Contains(body, `"code":"`+row.code+`"`) ||
					(row.retryAfter != "" && response.Header().Get("Retry-After") != row.retryAfter) {
					t.Fatalf("an agents list %s: status %d, Retry-After %q: %s, want 503 %s with Retry-After %q",
						when, response.Code, response.Header().Get("Retry-After"), body, row.code, row.retryAfter)
				}
			}
			if got := calls.Load(); got != 3 {
				t.Fatalf("the listener saw %d calls, want 3: the first list's fetch, and none for the list inside its silence", got)
			}
			var answered bool
			var reason, retryAfter string
			var sent time.Time
			if err := served.deps.Store.Pool.QueryRow(context.Background(), `select answered, coalesce(reason, ''), coalesce(retry_after, ''), sent_at from route_roster`).
				Scan(&answered, &reason, &retryAfter, &sent); err != nil {
				t.Fatalf("read the stored listener answer: %v", err)
			}
			if answered || reason != row.reason || retryAfter != row.retryAfter || !sent.After(recoveredSent) {
				t.Fatalf("after the ordinary fetch failed the row holds answered=%t reason %q Retry-After %q sent at %s, want a silence naming %q with Retry-After %q sent after the recovered answer's %s",
					answered, reason, retryAfter, sent, row.reason, row.retryAfter, recoveredSent)
			}
		})
	}
}

// A read that asks the listener itself - GET /api/v2/agents in the uncached mode of an end-to-end
// process, as during a shutdown drain - answers the listener's failure while the stored answer is
// still inside its TTL, as it did before a silence stopped replacing such an answer
// (storeRouteRosterQuery): the store keeps that answer for every process, and this read, which
// asked the listener on its own request, answers 503 rather than an answer it did not get.
func TestAnAgentsPageThatAsksTheListenerItselfAnswersItsFailureOverAFreshStoredAnswer(t *testing.T) {
	t.Parallel()
	listener := newRosterListener(t)
	listener.answers(t, []envoy.Session{{SessionID: "ses-sre", Title: "worker", Roles: []string{"sre"}, LastSeen: 1}})
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.url, listenerRosterUncached: true})
	// pastTheRun, so the answer the first page stores is inside its TTL for the whole run.
	served.rosters.ttl = pastTheRun

	if response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/agents", nil, "alice"); response.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/agents with the listener up: status %d: %s", response.Code, response.Body.String())
	}
	_, answerSent := storedRosterAnswer(t, served)
	listener.fail()
	if response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/agents", nil, "alice"); response.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /api/v2/agents with the listener down: status %d: %s, want 503", response.Code, response.Body.String())
	}
	if answered, sent := storedRosterAnswer(t, served); !answered || !sent.Equal(answerSent) {
		t.Fatalf("after the failed page the row holds answered=%t sent at %s, want the answer sent at %s still stored", answered, sent, answerSent)
	}
}
