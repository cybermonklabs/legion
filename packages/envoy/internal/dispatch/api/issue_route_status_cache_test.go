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
// stored answer fails the test. It calls t, so it runs on the test's goroutine: a read on a
// goroutine of its own is startRosterRead's.
func readRoster(t *testing.T, served *server, ctx context.Context) routeRoster {
	t.Helper()
	roster, err := served.readRouteRoster(ctx)
	if err != nil {
		t.Errorf("read the route roster: %v", err)
	}
	return roster
}

// rosterRead is what one read of served's route roster answered: the roster, and the error of a
// failed read of the stored answer.
type rosterRead struct {
	roster routeRoster
	err    error
}

// startRosterRead starts a read of served's route roster on a goroutine of its own, on a request
// that never ends, and returns the channel its answer arrives on. The goroutine calls no method of
// t: a wait that gives up or a check that fails can end the test before the read returns, and a
// failure reported after the test has completed panics the whole test binary. The test's
// goroutine reports the answer (receiveRoster).
func startRosterRead(served *server) <-chan rosterRead {
	answer := make(chan rosterRead, 1)
	go func() {
		roster, err := served.readRouteRoster(context.Background())
		answer <- rosterRead{roster: roster, err: err}
	}()
	return answer
}

// receiveRoster waits for the answer of a read startRosterRead started (testwait.Receive, under
// what) and returns its roster: a failed read of the stored answer fails the test, as readRoster's
// does.
func receiveRoster(t *testing.T, what string, answer <-chan rosterRead) routeRoster {
	t.Helper()
	read := testwait.Receive(t, what, answer)
	if read.err != nil {
		t.Errorf("read the route roster: %v", read.err)
	}
	return read.roster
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

	answer := startRosterRead(served)
	fake.AwaitArmedAt(t, "the fetch's bound", bound)
	// The bound is armed before the call leaves, so the clock moves only once the call has reached
	// the listener: moved sooner, it would end the fetch before the call was made.
	awaitCalls(t, calls, 1)
	fake.Set(bound)
	roster := receiveRoster(t, "the first read's answer once its fetch's bound ran out", answer)
	if roster.answered {
		t.Fatal("a read answered a roster though the listener never answered")
	}
	if roster.err == nil || !strings.Contains(roster.err.Error(), context.DeadlineExceeded.Error()) || strings.Contains(roster.err.Error(), envoy.ErrCallWindow.Error()) {
		t.Fatalf("the first read's fetch ended with %v, want its own %s bound's %v, not the listener client's window (%v)", roster.err, routeRosterTimeout, context.DeadlineExceeded, envoy.ErrCallWindow)
	}
	sent, _ := storedRosterTimes(t, served)
	second := receiveRoster(t, "a read inside the silence window to answer from the stored silence", startRosterRead(served))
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
	answer := startRosterRead(served)
	awaitCalls(t, calls, 1)
	held := databaseNow(t, served.deps.Store.Pool)
	release()
	if !receiveRoster(t, "the first read's answer once the listener was released", answer).answered {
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

	answer := startRosterRead(served)
	fake.AwaitArmedAt(t, "the fetch's bound", bound)
	awaitCalls(t, calls, 1)
	held := databaseNow(t, served.deps.Store.Pool)
	fake.Set(bound)
	if receiveRoster(t, "the first read's answer once its fetch's bound ran out", answer).answered {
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
	second := receiveRoster(t, "a read inside the silence window to answer from the stored silence", startRosterRead(served))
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
	answer := startRosterRead(served)
	awaitCalls(t, calls, 1)
	shutdown()
	roster := receiveRoster(t, "the answer of a read waiting on a listener that hangs, once the shutdown began", answer)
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
	answers := make([]<-chan rosterRead, readers)
	for index := range answers {
		answers[index] = startRosterRead(served)
	}
	awaitCalls(t, calls, 1)
	awaitRosterWaits(t, served, calls, readers)
	release()
	// Every wait gives up at the same moment, so the first read with no answer by then fails the
	// test with this text.
	what := fmt.Sprintf("the %d reads to answer once the listener answered its one call", readers)
	results := make([]routeRoster, readers)
	for index, answer := range answers {
		results[index] = receiveRoster(t, what, answer)
	}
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
