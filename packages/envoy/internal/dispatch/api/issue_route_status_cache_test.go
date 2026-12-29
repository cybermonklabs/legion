package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func detailReach(t *testing.T, handler http.Handler, key string) string {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%s", key, response.Code, response.Body.String())
	}
	issue := decodeBody[routedIssue](t, response)
	return reachText(issue.RouteStatus, issue.RouteHolder)
}

func sreReach(roster routeRoster) string {
	route := "role:sre"
	reach := roster.reach(&route)
	return reachText(reach.RouteStatus, reach.RouteHolder)
}

func readRoster(t *testing.T, served *server, ctx context.Context) routeRoster {
	t.Helper()
	roster, err := served.readRouteRoster(ctx)
	if err != nil {
		t.Errorf("read the route roster: %v", err)
	}
	return roster
}

type rosterRead struct {
	roster routeRoster
	err    error
}

func startRosterRead(served *server) <-chan rosterRead {
	answer := make(chan rosterRead, 1)
	go func() {
		roster, err := served.readRouteRoster(context.Background())
		answer <- rosterRead{roster: roster, err: err}
	}()
	return answer
}

func receiveRoster(t *testing.T, what string, answer <-chan rosterRead) routeRoster {
	t.Helper()
	read := testwait.Receive(t, what, answer)
	if read.err != nil {
		t.Errorf("read the route roster: %v", read.err)
	}
	return read.roster
}

var rosterTestStart = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

func heldRosterServer(t *testing.T) (served *server, calls *atomic.Int32, release func()) {
	t.Helper()
	return heldRosterServerOn(t, testServerOptions{clock: clocktest.Held()})
}

func heldRosterServerOn(t *testing.T, options testServerOptions) (served *server, calls *atomic.Int32, release func()) {
	t.Helper()
	options.envoyURL, calls, release = heldRosterListener(t)
	_, _, _, served = newRegisteredTestServer(t, options)
	served.rosters.ttl = pastTheRun
	return served, calls, release
}

func heldRosterMux(t *testing.T, mux *http.ServeMux, deps Deps) (served *server, calls *atomic.Int32, release func()) {
	t.Helper()
	listenerURL, calls, release := heldRosterListener(t)
	deps.Clock = clocktest.Held()
	deps.Envoy = envoy.New(listenerURL, envoy.WithClock(deps.Clock))
	served = register(mux, t.Context(), deps)
	served.rosters.ttl = pastTheRun
	return served, calls, release
}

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
	testcleanup.Add(t, listener.Close)
	testcleanup.Add(t, release)
	return listener.URL, calls, release
}

func awaitCalls(t *testing.T, calls *atomic.Int32, want int32) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the listener to see %d calls (the calls it saw)", want), func() (int32, bool) {
		seen := calls.Load()
		return seen, seen >= want
	})
}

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

func storedRosterTimes(t *testing.T, served *server) (sent, expires time.Time) {
	t.Helper()
	if err := served.deps.Store.Pool.QueryRow(context.Background(), `select sent_at, expires_at from route_roster`).Scan(&sent, &expires); err != nil {
		t.Fatalf("read the stored listener answer: %v", err)
	}
	return sent, expires
}

func expireStoredRoster(t *testing.T, served *server) {
	t.Helper()
	if _, err := served.deps.Store.Pool.Exec(context.Background(), `update route_roster set expires_at = now() - interval '1 second'`); err != nil {
		t.Fatalf("expire the stored listener answer: %v", err)
	}
}

func TestTwoIssueReadsWithinTheTTLMakeOneListenerCall(t *testing.T) {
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
	roster.end("ses-sre")
	if got := detailReach(t, handler, key); got != "live ses-sre" {
		t.Fatalf("second read inside the TTL: %s, want the cached live ses-sre", got)
	}
	if calls := roster.lookups.Load() - before; calls != 1 {
		t.Fatalf("two reads inside the TTL made %d listener calls, want 1", calls)
	}
}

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
	var began time.Time
	var batch pgx.Batch
	batch.Queue(`select now() from pg_sleep(0.001)`).QueryRow(func(row pgx.Row) error { return row.Scan(&began) })
	read := served.queueRouteRoster(&batch)
	if err := served.deps.Store.Pool.SendBatchInOneTrip(t.Context(), &batch).Close(); err != nil {
		t.Fatalf("read the stored answer behind another statement of its batch: %v", err)
	}
	if !read.now.After(began) {
		t.Fatalf("the stored answer is judged at %s, when its batch began, not when its own statement ran", read.now)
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

func TestAFailingListenerIsAskedOnceWithinTheSilenceWindow(t *testing.T) {
	t.Parallel()
	roster := &fakeRoster{}
	roster.down.Store(true)
	handler, _, served := cachedRouteStatusServer(t, roster)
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

func TestAListenerThatDoesNotAnswerHoldsAReadOnlyForTheFetchBound(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(rosterTestStart)
	served, calls, _ := heldRosterServerOn(t, testServerOptions{clock: fake})
	served.rosters.silenceTTL = pastTheRun
	bound := rosterTestStart.Add(routeRosterTimeout)

	answer := startRosterRead(served)
	fake.AwaitArmedAt(t, "the fetch's bound", bound)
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

type heldSnapshot struct {
	armed atomic.Bool
	act   func()
}

func (*heldSnapshot) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (*heldSnapshot) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (*heldSnapshot) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (h *heldSnapshot) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	if (data.SQL == inboxRowsQuery(false) || data.SQL == askSnapshotV2Query) && h.armed.CompareAndSwap(true, false) {
		h.act()
	}
}

func (*heldSnapshot) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func TestAnAskListAnswersNoKeptRouteThatExpiredWhileItHeldItsSnapshot(t *testing.T) {
	t.Parallel()
	for _, kept := range []struct {
		name      string
		byAnother bool
		expires   bool
		wantRoute string
		wantCalls int32
	}{
		{"the kept answer still holds", false, false, model.RouteLive, 1},
		{"the kept answer has expired", false, true, model.RouteNoHolder, 2},
		{"another server's answer still holds", true, false, model.RouteLive, 1},
	} {
		for index, list := range []string{"the Inbox", "the ask list"} {
			t.Run(kept.name+"/"+list, func(t *testing.T) {
				t.Parallel()
				roster, snapshot := &fakeRoster{}, &heldSnapshot{}
				roster.set("s1")
				handler, _, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: rosterListenerURL(t, roster), clock: clocktest.Held(), tracer: snapshot})
				served.rosters.ttl = pastTheRun
				openAskAs(t, handler, routedIssueKey(t, handler, "session:s1"), "s1", "Routed question?")
				roundTripSeedRead[json.RawMessage](t, handler, "/api/v1/agents")
				expireStoredRoster(t, served)
				refresher := handler
				if kept.byAnother {
					refresher, _ = secondRouteStatusServer(t, served)
				}
				before := roster.lookups.Load()
				snapshot.act = func() {
					roundTripSeedRead[json.RawMessage](t, refresher, "/api/v1/agents")
					roster.end("s1")
					if kept.expires {
						served.rosters.ttl = time.Nanosecond
						expireStoredRoster(t, served)
					}
				}
				snapshot.armed.Store(true)
				read := dispatchRequest(t, handler, http.MethodGet, routedListTargets[index], nil, "alice")
				requireRoundTripSeedResponse(t, read, http.StatusOK, "read "+list)
				if snapshot.armed.Load() {
					t.Fatalf("%s never read its rows in a batch, so nothing was refreshed behind its snapshot", list)
				}
				calls := roster.lookups.Load() - before
				if want := `"route_status":"` + kept.wantRoute + `"`; !strings.Contains(read.Body.String(), want) || calls != kept.wantCalls {
					t.Errorf("%s made %d listener calls and answered %s, want %d and %s", list, calls, read.Body.String(), kept.wantCalls, want)
				}
			})
		}
	}
}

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
	awaitRosterWaits(t, served, calls, 3)

	cancelLeader()
	cancelJoiner()
	for name, answer := range map[string]<-chan routeRoster{"the read that started the fetch": leader, "a read that joined it": joiner} {
		if roster := testwait.Receive(t, "the answer of "+name+" once its request ended", answer); roster.answered {
			t.Fatalf("%s answered a roster though the listener has not answered yet", name)
		}
	}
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

func forgetBuiltRoster(served *server) {
	served.rosters.mu.Lock()
	defer served.rosters.mu.Unlock()
	served.rosters.builtSent = time.Time{}
}

func TestTheAskReadsAnswerWhileALockHoldsTheStorageOfTheListenersAnswer(t *testing.T) {
	t.Parallel()
	seeder, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	issue := routedIssueKey(t, seeder, "role:sre")
	ask := openAskAs(t, seeder, issue, "s1", "Routed question?")
	if _, err := database.Pool.Exec(t.Context(), `
		insert into route_roster (answered, sessions, sent_at, expires_at)
		values (true, '[]', now() - interval '2 minutes', now() - interval '1 minute')
	`); err != nil {
		t.Fatalf("store an expired listener answer: %v", err)
	}
	lifetime, shutdown := context.WithCancel(t.Context())
	defer shutdown()
	listenerURL, calls, answer := heldRosterListener(t)
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store: database, settle: time.Hour, envoyURL: listenerURL, clock: clocktest.Held(), lifetime: lifetime,
	})
	served.rosters.ttl = pastTheRun
	const lockTheRow = `select 1 from route_roster for update`
	release := holdLock(t, database, lockTheRow)
	requireOneStorageHeld := func(after string) {
		t.Helper()
		testwait.Until(t, "one storage of a listener answer to wait for the lock "+after+" (the sessions waiting)", func() (int, bool) {
			waiting := lockWaiters(t, database)
			return waiting, waiting == 1
		})
	}
	start := func(target string) <-chan string {
		body := make(chan string, 1)
		go func() { body <- dispatchRequest(t, handler, http.MethodGet, target, nil, "alice").Body.String() }()
		return body
	}
	requireLive := func(target string, body <-chan string) {
		t.Helper()
		if got := testwait.Receive(t, "GET "+target+" to answer while a lock holds the storage of the listener's answer", body); !strings.Contains(got, liveRouteMember) {
			t.Errorf("GET %s answers no live route: %s", target, got)
		}
	}

	targets := append([]string{
		"/api/v2/me/inbox", "/api/v1/asks/" + ask, "/api/v2/asks/" + ask + "?include=thread",
		"/api/v1/issues/" + issue + "/asks?thread=1", "/api/v2/issues/" + issue + "/asks?include=thread",
	}, routedListTargets...)
	bodies := make([]<-chan string, len(targets))
	for index, target := range targets {
		bodies[index] = start(target)
	}
	awaitCalls(t, calls, 1)
	awaitRosterWaits(t, served, calls, int32(len(targets)))
	answer()
	for index, target := range targets {
		requireLive(target, bodies[index])
	}
	requireOneStorageHeld("once the reads answered")
	requireLive(targets[0], start(targets[0]))
	if got := calls.Load(); got != 1 {
		t.Fatalf("%d reads inside the TTL made %d listener calls, want 1", len(targets)+1, got)
	}

	forgetBuiltRoster(served)
	testwait.Returns(t, "an agents list to answer from a call of its own while the lock holds the storage of the answer before", func() { agentIDs(t, handler) })
	if got := calls.Load(); got != 2 {
		t.Fatalf("a read past the first answer made %d listener calls in all, want 2", got)
	}
	requireOneStorageHeld("after a second answer")

	release()
	testwait.Returns(t, "the storage to end once the lock is released", served.readWorkers.Wait)
	other, _ := secondRouteStatusServer(t, served)
	if got := detailReach(t, other, issue); got != "live ses-sre" || calls.Load() != 2 {
		t.Fatalf("another server reads %s with %d listener calls in all, want the stored live ses-sre with 2", got, calls.Load())
	}

	expireStoredRoster(t, served)
	forgetBuiltRoster(served)
	holdLock(t, database, lockTheRow)
	requireLive(targets[0], start(targets[0]))
	requireOneStorageHeld("before the shutdown")
	if !workRunning(&served.detached) {
		t.Fatal("the storage of a listener answer is no part of the server's background work")
	}
	shutdown()
	testwait.Returns(t, "the shutdown to end the storage that the lock holds", served.detached.Wait)
}
