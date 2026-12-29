package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
	testwait.Returns(t, "the storage of the listener's answer to end", served.readWorkers.Wait)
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
	testwait.Returns(t, "the storage of the listener's failure to end", served.readWorkers.Wait)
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

func TestAFetchThatCannotReadTheStoredAnswerAsksTheListener(t *testing.T) {
	t.Parallel()
	fake, gate, roster := clocktest.New(rosterTestStart), storetest.NewStatementGate(), &fakeRoster{}
	roster.set("ses-sre", "sre")
	_, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: rosterListenerURL(t, roster), clock: fake, tracer: gate})
	served.rosters.ttl = pastTheRun
	seedStoredAnswer(t, served, -time.Second)
	reached, locked := make(chan struct{}), make(chan struct{})
	proceed := sync.OnceFunc(func() { close(locked) })
	testcleanup.Add(t, proceed)
	gate.Arm(func(data pgx.TraceQueryStartData) bool { return data.SQL == routeRosterStateQuery }, func(context.Context, *pgx.Conn) {
		close(reached)
		<-locked
	})

	read := startStateRead(served)
	testwait.Receive(t, "the fetch to read the stored answer again", reached)
	held := holdGateRow(t, database, "the table of the stored answer", `lock table route_roster in access exclusive mode`)
	proceed()
	storetest.WaitForStatementBehind(t, database, held.tx, routeRosterStateQuery)
	bound := rosterTestStart.Add(routeRosterTimeout)
	fake.AwaitArmedAt(t, "the limit of the fetch's read of the stored answer", bound)
	if calls := roster.lookups.Load(); calls != 0 {
		t.Fatalf("the fetch made %d listener calls before its read of the stored answer ended, want none", calls)
	}
	fake.Set(bound)
	if got := sreReach(receiveRoster(t, "the state read to answer while no statement reads the stored answer", read)); got != "live ses-sre" {
		t.Fatalf("the state read answered %s, want the listener's live ses-sre", got)
	}
	held.release()
	awaitRosterStorage(t, served)

	roster.end("ses-sre")
	roster.set("ses-next", "sre")
	expireStoredRoster(t, served)
	if got := stateReach(t, served); got != "live ses-next" || roster.lookups.Load() != 2 {
		t.Fatalf("the next state read answered %s with %d listener calls in all, want live ses-next with 2", got, roster.lookups.Load())
	}
}

func TestAStoreOfAnAnswerThatDoesNotEndIsGivenUpAtItsLimit(t *testing.T) {
	t.Parallel()
	fake, roster := clocktest.New(rosterTestStart), &fakeRoster{}
	roster.set("ses-sre", "sre")
	_, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: rosterListenerURL(t, roster), clock: fake})
	served.rosters.ttl = pastTheRun
	seedStoredAnswer(t, served, -time.Second)
	_, seeded := storedRosterAnswer(t, served)
	held := holdGateRow(t, database, "the row of the stored answer", `select 1 from route_roster for update`)

	waiting := startRosterRead(served)
	storing := storetest.WaitForStatementBehind(t, database, held.tx, storeRouteRosterQuery)
	bound := rosterTestStart.Add(routeRosterStoreTimeout)
	fake.AwaitArmedAt(t, "the limit of the store", bound)
	fake.Set(bound)
	if got := sreReach(receiveRoster(t, "the read that waits for the store to answer", waiting)); got != "live ses-sre" {
		t.Fatalf("the read that waited for the store answered %s, want the listener's live ses-sre", got)
	}
	awaitRosterStorage(t, served)
	testwait.Until(t, "the backend of the store that was given up to end", func() (storetest.Backend, bool) {
		backend := storetest.ReadBackend(database, storing)
		return backend, backend.Err == nil && !backend.There
	})
	if _, sent := storedRosterAnswer(t, served); !sent.Equal(seeded) {
		t.Fatalf("the store that was given up stored the answer sent at %s, want the one sent at %s kept", sent, seeded)
	}
	held.release()

	roster.end("ses-sre")
	roster.set("ses-next", "sre")
	if got := sreReach(readRoster(t, served, t.Context())); got != "live ses-next" || roster.lookups.Load() != 2 {
		t.Fatalf("the next read answered %s with %d listener calls in all, want live ses-next with 2", got, roster.lookups.Load())
	}
	if _, sent := storedRosterAnswer(t, served); !sent.After(seeded) {
		t.Fatalf("the stored answer was sent at %s after the next read, want one newer than %s", sent, seeded)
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

const (
	aheadTTL       = 8 * pastTheRun
	aheadFetch     = pastTheRun
	withinTheLead  = pastTheRun
	outsideTheLead = 3 * pastTheRun
)

func seedStoredAnswer(t *testing.T, served *server, left time.Duration) {
	t.Helper()
	storeAnswer(t, served, buildRouteRoster([]envoy.Session{{SessionID: "ses-old", Title: "worker", Roles: []string{"sre"}, State: envoy.StateLive}}), left)
}

func storeAnswer(t *testing.T, served *server, answer routeRoster, left time.Duration) {
	t.Helper()
	sent := databaseNow(t, served.deps.Store.Pool)
	if stored, _ := served.storeRouteRoster(context.Background(), sent, answer); stored.answered != answer.answered || !stored.sent.Equal(sent) {
		t.Fatalf("store the seeded answer: the store answered a roster sent at %s (answered %t), want the answer sent at %s (answered %t)",
			stored.sent, stored.answered, sent, answer.answered)
	}
	storedRosterExpiresIn(t, served, left)
}

func storedRosterExpiresIn(t *testing.T, served *server, left time.Duration) {
	t.Helper()
	tag, err := served.deps.Store.Pool.Exec(context.Background(), `update route_roster set expires_at = now() + make_interval(secs => $1::float8)`, left.Seconds())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("move the stored listener answer's expiry %s past the database's clock: %d rows (%v), want the one stored row", left, tag.RowsAffected(), err)
	}
}

func storedRosterAnswer(t *testing.T, served *server) (answered bool, sent time.Time) {
	t.Helper()
	if err := served.deps.Store.Pool.QueryRow(context.Background(), `select answered, sent_at from route_roster`).Scan(&answered, &sent); err != nil {
		t.Fatalf("read the stored listener answer: %v", err)
	}
	return answered, sent
}

func setLastFetch(served *server, took time.Duration) {
	served.rosters.mu.Lock()
	defer served.rosters.mu.Unlock()
	served.rosters.took = took
}

func rosterFetchInFlight(served *server) *rosterFetch {
	served.rosters.mu.Lock()
	defer served.rosters.mu.Unlock()
	return served.rosters.fetch
}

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
	testwait.Receive(t, "the fetch the read within the lead started to end once the listener answered", fetch.stored)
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

func TestAStoredSilenceInsideItsWindowStartsNoFetchAhead(t *testing.T) {
	t.Parallel()
	served, calls, _ := heldRosterServer(t)
	served.rosters.ttl, served.rosters.silenceTTL = aheadTTL, aheadTTL
	sent := databaseNow(t, served.deps.Store.Pool)
	if stored, _ := served.storeRouteRoster(context.Background(), sent, routeRoster{reason: model.RouteReasonUnreachable, err: errListenerSilence}); stored.answered || !stored.sent.Equal(sent) {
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

func TestAnEarlyFetchThatFailsAfterTheAnswerExpiredStoresNoSilence(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                     string
		fail                     func(http.ResponseWriter)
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

func TestAnEarlySuccessfulFetchThatExpiredBeforeTheReadIsFetchedAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		blockedStore bool
		refusedStore bool
	}{
		{name: "the listener holds the successful answer"},
		{name: "the store holds the successful answer", blockedStore: true},
		{name: "the store refuses the expired successful answer", blockedStore: true, refusedStore: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			gate := make(chan struct{})
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/sessions" {
					http.NotFound(w, r)
					return
				}
				if calls.Add(1) == 1 {
					<-gate
					_, _ = w.Write([]byte(`[{"session_id":"ses-expired","title":"worker","roles":["sre"]}]`))
					return
				}
				_, _ = w.Write([]byte(`[{"session_id":"ses-sre","title":"worker","roles":["sre"]}]`))
			}))
			var once sync.Once
			release := func() { once.Do(func() { close(gate) }) }
			testcleanup.Add(t, listener.Close)
			testcleanup.Add(t, release)
			statements := storetest.NewStatementGate()
			_, _, _, served := newRegisteredTestServer(t, testServerOptions{
				envoyURL: listener.URL, clock: clocktest.Held(), tracer: statements,
			})
			served.rosters.ttl = aheadTTL
			seedStoredAnswer(t, served, withinTheLead)
			setLastFetch(served, aheadFetch)
			if got := sreReach(readRoster(t, served, context.Background())); got != "live ses-old" {
				t.Fatalf("the read within the lead read %s, want live ses-old", got)
			}
			awaitCalls(t, &calls, 1)
			early := rosterFetchInFlight(served)
			if early == nil || early.ahead.IsZero() {
				t.Fatal("the read within the lead started no early fetch")
			}
			served.rosters.ttl = 0
			expireStoredRoster(t, served)

			var unblockStore func()
			if row.refusedStore {
				execAll(t, served.deps.Store.Pool, "refuse the expired listener answer", `
					create function refuse_expired_roster() returns trigger language plpgsql as $$
					begin
						if new.sessions->0->>'session_id' = 'ses-expired' then
							raise exception 'the test refuses the expired listener answer';
						end if;
						return new;
					end $$;
					create trigger refuse_expired_roster before update on route_roster
					for each row execute function refuse_expired_roster()`)
			}
			if row.blockedStore {
				holder := beginRowTx(t, served.deps.Store)
				if _, err := holder.Exec(context.Background(), `select id from route_roster for update`); err != nil {
					t.Fatalf("hold the stored roster while the successful fetch stores: %v", err)
				}
				pids := make(chan uint32, 1)
				statements.Arm(func(data pgx.TraceQueryStartData) bool {
					return data.SQL == storeRouteRosterQuery
				}, func(_ context.Context, conn *pgx.Conn) {
					pids <- conn.PgConn().PID()
				})
				release()
				pid := testwait.Receive(t, "the successful early fetch's store backend", pids)
				if _, ended := storetest.WaitForQueuedBehind(t, holder, pid, early.stored); ended {
					t.Fatal("the successful early fetch ended without its store waiting for the held row")
				}
				unblockStore = func() { commitTx(t, holder, "release the successful early fetch's store") }
			}
			observed := databaseNow(t, served.deps.Store.Pool)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			joined := make(chan rosterRead, 1)
			done := make(chan struct{})
			go func() {
				defer close(done)
				roster, err := served.readRouteRoster(ctx)
				joined <- rosterRead{roster: roster, err: err}
			}()
			testcleanup.Add(t, func() {
				cancel()
				release()
				testwait.ReceiveInCleanup(t, "the reader past the expired answer to stop", done)
			})
			awaitRosterWaits(t, served, &calls, 1)
			if row.blockedStore {
				unblockStore()
			} else {
				release()
			}
			if got := sreReach(receiveRoster(t, "the expired reader to fetch an answer newer than the expired speculative answer", joined)); got != "live ses-sre" {
				t.Fatalf("the read at %s answered %s, want a new fetch's live ses-sre, not the early answer whose send-based TTL had already expired", observed, got)
			}
			if got := calls.Load(); got != 2 {
				t.Fatalf("the listener saw %d calls, want the expired speculative fetch and the reader's new fetch", got)
			}
			if !early.roster.sent.Before(observed) {
				t.Fatalf("the early fetch was sent at %s, want before the expired reader's observation at %s", early.roster.sent, observed)
			}
			stored := requireStoredAnswer(t, served.deps.Store, []envoy.Session{
				{SessionID: "ses-sre", Title: "worker", Roles: []string{"sre"}, State: envoy.StateLive},
			}, early.roster.sent)
			requireRosterKept(t, served.deps.Store, stored, row.name)
		})
	}
}

func TestAReadThatJoinsAFreshEarlyFetchTakesItsAnswer(t *testing.T) {
	t.Parallel()
	served, calls, release := heldRosterServer(t)
	served.rosters.ttl = aheadTTL
	seedStoredAnswer(t, served, withinTheLead)
	setLastFetch(served, aheadFetch)
	if got := sreReach(readRoster(t, served, context.Background())); got != "live ses-old" {
		t.Fatalf("the read within the lead read %s, want the stored answer's live ses-old", got)
	}
	awaitCalls(t, calls, 1)
	expireStoredRoster(t, served)
	joined := startRosterRead(served)
	awaitRosterWaits(t, served, calls, 1)
	release()
	if got := sreReach(receiveRoster(t, "the read that joined the early fetch to answer", joined)); got != "live ses-sre" {
		t.Fatalf("the read that joined the early fetch read %s, want that fetch's live ses-sre", got)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("the listener saw %d calls, want the early fetch's 1: the joined read takes its fresh answer", got)
	}
}

func TestAnAgentsPageThatAsksTheListenerItselfAnswersItsFailureOverAFreshStoredAnswer(t *testing.T) {
	t.Parallel()
	listener := newRosterListener(t)
	listener.answers(t, []envoy.Session{{SessionID: "ses-sre", Title: "worker", Roles: []string{"sre"}, LastSeen: 1}})
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.url, listenerRosterUncached: true})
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

func requireAgentsPage(t *testing.T, response *httptest.ResponseRecorder, what string, want ...string) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/agents %s: status %d: %s", what, response.Code, response.Body.String())
	}
	if got := sessionIDsOf(agentRowsOf(t, decodeBody[agentsPage](t, response).Items)); !slices.Equal(got, want) {
		t.Fatalf("GET /api/v2/agents %s lists %v, want %v", what, got, want)
	}
}

func TestTheV2AgentsPageTakesNoSessionsFromTheStoredAnswer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	listenerURL, calls := sessionsListener(t, `[]`)
	process := func() (http.Handler, *server) {
		handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: database, envoyURL: listenerURL, clock: clocktest.Held()})
		return handler, served
	}
	_, storing := process()
	cold, _ := process()
	behind, _ := process()
	control, _ := process()
	seedStoredAnswer(t, storing, pastTheRun)
	key := routedIssueKey(t, behind, "role:sre")
	requireReach(t, behind, key, "live", "ses-old", "")
	storeAnswer(t, storing, buildRouteRoster([]envoy.Session{
		{SessionID: "ses-new", Title: "worker", Roles: []string{"sre"}, LastSeen: 2, State: envoy.StateLive},
		{SessionID: "ses-quiet", Title: "worker", LastSeen: 1, State: envoy.StateUnresponsive},
	}), pastTheRun)

	rename := func(from, to string) {
		if _, err := database.Pool.Exec(ctx, `alter table route_roster rename column `+from+` to `+to); err != nil {
			t.Fatalf("rename route_roster.%s: %v", from, err)
		}
	}
	rename("sessions", "sessions_withheld")
	requireAgentsPage(t, dispatchRequest(t, cold, http.MethodGet, "/api/v2/agents", nil, "alice"),
		"in a process that has read no stored answer", "ses-new", "ses-quiet")
	requireAgentsPage(t, dispatchRequest(t, behind, http.MethodGet, "/api/v2/agents", nil, "alice"),
		"in a process that holds an older answer", "ses-new", "ses-quiet")
	if response := dispatchRequest(t, control, http.MethodGet, "/api/v1/agents", nil, "alice"); response.Code == http.StatusOK {
		t.Fatalf("GET /api/v1/agents, which lists the stored sessions, answered %s with the column withheld: the test refuses no read of it", response.Body.String())
	}
	rename("sessions_withheld", "sessions")

	for name, handler := range map[string]http.Handler{"had read no stored answer": cold, "held an older answer": behind} {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/agents", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/agents after the page of a process that %s: status %d: %s", name, response.Code, response.Body.String())
		}
		states := map[string]string{}
		for _, session := range decodeBody[[]envoy.Session](t, response) {
			states[session.SessionID] = session.State
		}
		if want := map[string]string{"ses-new": envoy.StateLive, "ses-quiet": envoy.StateUnresponsive}; !maps.Equal(states, want) {
			t.Errorf("GET /api/v1/agents after the page of a process that %s lists %v, want %v", name, states, want)
		}
		requireReach(t, handler, key, "live", "ses-new", "")
	}
	if got := calls.Load(); got != 0 {
		t.Errorf("the listener saw %d calls, want none: the stored answer was fresh throughout", got)
	}
}

func TestAnAgentsPageThatJoinsAnEarlyFetchTakesNoSessionsFromTheStoredAnswer(t *testing.T) {
	t.Parallel()
	listenerURL, calls, release := heldRosterListener(t)
	sent := &storetest.SentStatements{}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store: storetest.SentStore(t, storetest.Open(t), sent), envoyURL: listenerURL, clock: clocktest.Held(),
	})
	served.rosters.ttl = aheadTTL
	seedStoredAnswer(t, served, withinTheLead)
	setLastFetch(served, aheadFetch)
	page := func() *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodGet, "/api/v2/agents", nil, "alice")
	}
	requireAgentsPage(t, page(), "within the lead", "ses-old")
	awaitCalls(t, calls, 1)
	expireStoredRoster(t, served)
	before := len(sent.Statements())
	joined := make(chan *httptest.ResponseRecorder, 1)
	go func() { joined <- page() }()
	awaitRosterWaits(t, served, calls, 1)
	release()
	requireAgentsPage(t, testwait.Receive(t, "the page that joined the early fetch to answer", joined), "past the early fetch", "ses-sre")
	if got := calls.Load(); got != 1 {
		t.Fatalf("the listener saw %d calls, want the early fetch's 1", got)
	}
	for _, statement := range sent.Statements()[before:] {
		if strings.Contains(statement.SQL, "route_roster") && !strings.Contains(statement.SQL, "insert into route_roster") {
			if strings.Contains(statement.SQL, "sessions") {
				t.Errorf("the page took the stored answer's sessions: %s", statement.SQL)
			}
		}
	}
}

func TestTheV2AgentsPageRefusesFromAStoredFailureAsTheV1ListDoes(t *testing.T) {
	t.Parallel()
	for name, failure := range map[string]struct {
		stored     routeRoster
		code       string
		retryAfter string
	}{
		"refilling": {routeRoster{reason: model.RouteReasonRefilling, retryAfter: "7"}, "ENVOY_REFILLING", "7"},
		"silent":    {routeRoster{reason: model.RouteReasonUnreachable}, "ENVOY_UNAVAILABLE", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			listenerURL, calls := sessionsListener(t, `[]`)
			_, _, _, storing := newRegisteredTestServer(t, testServerOptions{store: database, envoyURL: listenerURL, clock: clocktest.Held()})
			storeAnswer(t, storing, failure.stored, pastTheRun)
			answers := map[string]*httptest.ResponseRecorder{}
			for _, target := range []string{"/api/v1/agents", "/api/v2/agents"} {
				handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database, envoyURL: listenerURL, clock: clocktest.Held()})
				response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
				answers[target] = response
				if response.Code != http.StatusServiceUnavailable || decodeBody[refusalAnswer](t, response).Code != failure.code ||
					response.Header().Get("Retry-After") != failure.retryAfter {
					t.Errorf("GET %s: status %d, Retry-After %q: %s, want 503 %s with Retry-After %q", target, response.Code,
						response.Header().Get("Retry-After"), response.Body.String(), failure.code, failure.retryAfter)
				}
			}
			if v1, v2 := decodeBody[refusalAnswer](t, answers["/api/v1/agents"]), decodeBody[refusalAnswer](t, answers["/api/v2/agents"]); v1 != v2 {
				t.Errorf("GET /api/v2/agents refuses with %+v, want the %+v of GET /api/v1/agents", v2, v1)
			}
			if got := calls.Load(); got != 0 {
				t.Errorf("the listener saw %d calls, want none: the stored failure was inside its window", got)
			}
		})
	}
}

func TestTheV2AgentsPageRepeatsTheErrorOfItsOwnListenerCall(t *testing.T) {
	t.Parallel()
	roster := &fakeRoster{}
	roster.down.Store(true)
	handler, _, served := cachedRouteStatusServer(t, roster)
	served.rosters.silenceTTL = pastTheRun
	first := dispatchRequest(t, handler, http.MethodGet, "/api/v2/agents", nil, "alice")
	if first.Code != http.StatusServiceUnavailable || !strings.Contains(first.Body.String(), "ENVOY_UNAVAILABLE") {
		t.Fatalf("GET /api/v2/agents with the listener down: status %d: %s, want 503 ENVOY_UNAVAILABLE", first.Code, first.Body.String())
	}
	for _, target := range []string{"/api/v2/agents", "/api/v1/agents"} {
		if again := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice"); again.Code != first.Code || again.Body.String() != first.Body.String() {
			t.Errorf("GET %s after the failed call: status %d: %s, want the first page's %s", target, again.Code, again.Body.String(), first.Body.String())
		}
	}
	if got := roster.lookups.Load(); got != 1 {
		t.Errorf("the listener saw %d calls, want 1 inside its silence window", got)
	}
}

func forgetBuiltRoster(served *server) {
	served.rosters.mu.Lock()
	defer served.rosters.mu.Unlock()
	served.rosters.fetched = routeRoster{}
	served.rosters.built.sent = time.Time{}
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
	requireLive(targets[0], start(targets[0]))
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

func startRosterRequest(t *testing.T, handler http.Handler, ctx context.Context, target string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	request := newDispatchRequest(t, http.MethodGet, target, nil, "alice").WithContext(ctx)
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answer <- response
	}()
	return answer
}

func requireRosterReadersWaiting(t *testing.T, served *server, want int32, answers ...<-chan *httptest.ResponseRecorder) {
	t.Helper()
	testwait.Until(t, "the agents reads to wait for roster storage (the reads waiting)", func() (int32, bool) {
		for _, answer := range answers {
			select {
			case response := <-answer:
				t.Fatalf("an agents read answered before storage: status %d: %s", response.Code, response.Body.String())
			default:
			}
		}
		waiting := served.rosters.waiting.Load()
		return waiting, waiting == want
	})
}

func requireWholeRoster(t *testing.T, response *httptest.ResponseRecorder, want string) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/agents: status %d: %s", response.Code, response.Body.String())
	}
	sessions := decodeBody[[]envoy.Session](t, response)
	if len(sessions) != 1 || sessions[0].SessionID != want {
		t.Fatalf("GET /api/v1/agents lists %+v, want only %s", sessions, want)
	}
}

func TestAgentsReadsBeforeAndAfterTheListenerAnswerWaitForItsStorage(t *testing.T) {
	t.Parallel()
	listenerURL, calls, releaseListener := heldRosterListener(t)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
		envoyURL: listenerURL, clock: clocktest.Held(), settle: time.Hour,
	})
	served.rosters.ttl = pastTheRun
	seedStoredAnswer(t, served, -time.Second)
	releaseStore := holdLock(t, database, `select 1 from route_roster for update`)
	earlyWhole := startRosterRequest(t, handler, t.Context(), "/api/v1/agents")
	awaitCalls(t, calls, 1)
	earlyPage := startRosterRequest(t, handler, t.Context(), "/api/v2/agents")
	requireRosterReadersWaiting(t, served, 2, earlyWhole, earlyPage)
	state := make(chan rosterRead, 1)
	go func() {
		roster, err := served.sendRouteRoster(t.Context()).finish(t.Context(), served, false)
		state <- rosterRead{roster, err}
	}()
	awaitRosterWaits(t, served, calls, 3)
	releaseListener()
	if got := sreReach(receiveRoster(t, "the live listener answer before its storage", state)); got != "live ses-sre" {
		t.Fatalf("the state read answered %s, want live ses-sre", got)
	}
	testwait.Until(t, "one roster store to wait on the row lock", func() (int, bool) {
		waiting := lockWaiters(t, database)
		return waiting, waiting == 1
	})
	lateWhole := startRosterRequest(t, handler, t.Context(), "/api/v1/agents")
	latePage := startRosterRequest(t, handler, t.Context(), "/api/v2/agents")
	cancelCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	canceled := startRosterRequest(t, handler, cancelCtx, "/api/v2/agents")
	requireRosterReadersWaiting(t, served, 5, earlyWhole, earlyPage, lateWhole, latePage, canceled)
	cancel()
	response := testwait.Receive(t, "the canceled agents read", canceled)
	if response.Code == http.StatusOK {
		t.Fatalf("a canceled page answered before storage: %s", response.Body.String())
	}
	requireRosterReadersWaiting(t, served, 4, earlyWhole, earlyPage, lateWhole, latePage)
	releaseStore()
	requireWholeRoster(t, testwait.Receive(t, "the v1 read that joined before the answer", earlyWhole), "ses-sre")
	requireAgentsPage(t, testwait.Receive(t, "the v2 read that joined before the answer", earlyPage), "after storage", "ses-sre")
	requireWholeRoster(t, testwait.Receive(t, "the v1 read that joined after the answer", lateWhole), "ses-sre")
	requireAgentsPage(t, testwait.Receive(t, "the v2 read that joined after the answer", latePage), "after storage", "ses-sre")
	if got := calls.Load(); got != 1 {
		t.Fatalf("the listener saw %d calls, want 1", got)
	}
}

func TestAnAgentsPageThatJoinsStorageReturnsBeforeTheNextSlowStore(t *testing.T) {
	t.Parallel()
	for _, fails := range []bool{false, true} {
		for _, staleQueued := range []bool{false, true} {
			name := "an answer valid when the page asked"
			if staleQueued {
				name = "a queued answer expired before the page asked"
			}
			if fails {
				name += "/the listener is refilling"
			} else {
				name += "/the listener answers"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				fake := clocktest.Held()
				var calls atomic.Int32
				listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path != "/v1/sessions" {
						http.NotFound(w, r)
						return
					}
					call := calls.Add(1)
					if fails {
						answerListRefilling(w, fmt.Sprint(call))
						return
					}
					_, _ = fmt.Fprintf(w, `[{"session_id":"ses-%d","title":"worker","roles":["sre"]}]`, call)
				}))
				testcleanup.Add(t, listener.Close)
				database := storetest.Open(t)
				heldQuery := newHeldStatement(t, routeRosterStateQuery)
				recheck := storetest.NewStatementGate()
				handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
					store: database, envoyURL: listener.URL, clock: fake, settle: time.Hour,
					tracer: multitracer.New(heldQuery, recheck),
				})
				served.rosters.ttl, served.rosters.silenceTTL = time.Nanosecond, time.Nanosecond
				seedStoredAnswer(t, served, -time.Second)
				execAll(t, database.Pool, "hold each successor store on its own lock", `
					create function hold_roster_successor() returns trigger language plpgsql as $$
					declare
						answer text := coalesce(new.sessions->0->>'session_id', 'ses-' || new.retry_after);
					begin
						if answer <> 'ses-1' then
							perform pg_advisory_xact_lock(hashtext('held-roster-' || answer));
						end if;
						return new;
					end $$;
					create trigger hold_roster_successor before insert on route_roster
					for each row execute function hold_roster_successor()`)
				releaseFirst := holdLock(t, database, `select 1 from route_roster for update`)
				holdSuccessor := func(round int) func() {
					return holdLock(t, database, `select pg_advisory_xact_lock(hashtext($1))`, fmt.Sprintf("held-roster-ses-%d", round))
				}
				releaseSecond := holdSuccessor(2)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				state := func(round int) {
					t.Helper()
					roster, err := served.sendRouteRoster(ctx).finish(ctx, served, false)
					if fails {
						if err != nil || roster.answered || roster.reason != model.RouteReasonRefilling || roster.retryAfter != fmt.Sprint(round) {
							t.Fatalf("state read %d answered %s with reason %q and Retry-After %q (%v), want that call's refilling answer", round, sreReach(roster), roster.reason, roster.retryAfter, err)
						}
					} else if err != nil || sreReach(roster) != fmt.Sprintf("live ses-%d", round) {
						t.Fatalf("state read %d answered %s (%v), want live ses-%d", round, sreReach(roster), err, round)
					}
				}
				awaitOneStore := func() {
					t.Helper()
					testwait.Until(t, "one roster store to wait on its database lock", func() (int, bool) {
						waiting := lockWaiters(t, database)
						return waiting, waiting == 1
					})
				}
				page := make(chan *httptest.ResponseRecorder, 1)
				pageEnded := make(chan struct{})
				startPage := func() {
					heldQuery.armed.Store(true)
					started := startRosterRequest(t, handler, ctx, "/api/v2/agents")
					go func() {
						defer close(pageEnded)
						page <- <-started
					}()
					testcleanup.Add(t, func() {
						cancel()
						heldQuery.let()
						testwait.ReceiveInCleanup(t, "the page reader to stop", pageEnded)
					})
					testwait.Receive(t, "the page's initial roster query to finish", heldQuery.reached)
				}
				if !staleQueued {
					startPage()
				}
				state(1)
				awaitOneStore()
				if !staleQueued {
					heldQuery.let()
					requireRosterReadersWaiting(t, served, 1, page)
				}
				fake.Advance(2 * routeRosterTTL)
				state(2)
				served.rosters.mu.Lock()
				first, second := served.rosters.storing, served.rosters.pending
				served.rosters.mu.Unlock()
				if first == nil || second == nil {
					t.Fatal("the listener's first two answers are not waiting on the active and successor stores")
				}
				if staleQueued {
					testwait.Until(t, "the queued answer to expire before the page asks", func() (time.Time, bool) {
						now := databaseNow(t, database.Pool)
						return now, now.After(second.roster.sent.Add(served.rosters.ttl))
					})
					startPage()
					heldQuery.let()
					requireRosterReadersWaiting(t, served, 1, page)
				}
				reread := make(chan struct{}, 1)
				watchRecheck := func() {
					recheck.Arm(func(data pgx.TraceQueryStartData) bool {
						return data.SQL == routeRosterStateQuery
					}, func(context.Context, *pgx.Conn) {
						reread <- struct{}{}
					})
				}
				if !staleQueued {
					watchRecheck()
				}
				releaseFirst()
				testwait.Receive(t, "the first slow store to finish", first.stored)
				awaitOneStore()
				wantRound, wantCalls := 1, int32(2)
				next, releaseNext := second, releaseSecond
				if staleQueued {
					releaseThird := holdSuccessor(3)
					state(3)
					served.rosters.mu.Lock()
					third := served.rosters.pending
					served.rosters.mu.Unlock()
					if third == nil {
						t.Fatal("the third listener answer is not queued behind the second store")
					}
					watchRecheck()
					fake.Advance(2 * routeRosterTTL)
					releaseSecond()
					testwait.Receive(t, "the expired queued answer's store to finish", second.stored)
					select {
					case response := <-page:
						t.Fatalf("the page returned the answer that had expired before it asked: status %d: %s", response.Code, response.Body.String())
					default:
					}
					awaitOneStore()
					testwait.Receive(t, "the page to reread after its expired queued answer", reread)
					requireRosterReadersWaiting(t, served, 1, page)
					releaseFourth := holdSuccessor(4)
					state(4)
					served.rosters.mu.Lock()
					fourth := served.rosters.pending
					served.rosters.mu.Unlock()
					if fourth == nil {
						t.Fatal("the fourth listener answer is not queued behind the page's second store")
					}
					watchRecheck()
					fake.Advance(2 * routeRosterTTL)
					releaseThird()
					testwait.Receive(t, "the page's second store to finish", third.stored)
					awaitOneStore()
					wantRound, wantCalls = 3, 4
					next, releaseNext = fourth, releaseFourth
				}
				fake.Advance(2 * routeRosterTTL)
				var response *httptest.ResponseRecorder
				testwait.Until(t, "the page to answer without another storage wait", func() (bool, bool) {
					select {
					case <-reread:
						cancel()
						testwait.Receive(t, "the page to stop after an unnecessary roster reread", page)
						t.Fatalf("the page reread the expired stored answer after store %d instead of returning before the next slow store", wantRound)
					default:
					}
					select {
					case response = <-page:
						return true, true
					default:
						return false, false
					}
				})
				select {
				case <-next.stored:
					t.Fatal("the next store finished before the page answered")
				default:
				}
				if fails {
					requireEnvoyRefilling(t, response, fmt.Sprint(wantRound))
				} else {
					requireAgentsPage(t, response, "before the next slow store", fmt.Sprintf("ses-%d", wantRound))
				}
				releaseNext()
				awaitRosterStorage(t, served)
				if got := calls.Load(); got != wantCalls {
					t.Fatalf("the listener saw %d calls, want the state reads' %d and none from the page", got, wantCalls)
				}
			})
		}
	}
}

func TestQueuedRosterAnswersShareOneStoreAndReadersFollowTheNewest(t *testing.T) {
	t.Parallel()
	for _, ending := range []string{"stored", "refused", "shutdown"} {
		t.Run(ending, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/sessions" {
					http.NotFound(w, r)
					return
				}
				_, _ = fmt.Fprintf(w, `[{"session_id":"ses-%d","title":"worker","roles":["sre"]}]`, calls.Add(1))
			}))
			testcleanup.Add(t, listener.Close)
			lifetime, shutdown := context.WithCancel(t.Context())
			defer shutdown()
			database := storetest.Open(t)
			statements := &storetest.SentStatements{}
			handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
				store: storetest.SentStore(t, database, statements), envoyURL: listener.URL, clock: clocktest.Held(), settle: time.Hour, lifetime: lifetime,
			})
			served.rosters.ttl = pastTheRun
			seedStoredAnswer(t, served, -time.Second)
			if ending == "refused" {
				execAll(t, database.Pool, "refuse the successor roster", `
					create function refuse_roster_successor() returns trigger language plpgsql as $$
					begin
						if new.sessions->0->>'session_id' <> 'ses-1' then
							raise exception 'the test refuses the successor roster';
						end if;
						return new;
					end $$;
					create trigger refuse_roster_successor before insert or update on route_roster
					for each row execute function refuse_roster_successor()`)
			}
			before := len(statements.Statements())
			release := holdLock(t, database, `select 1 from route_roster for update`)
			state := func(want string) {
				t.Helper()
				roster, err := served.sendRouteRoster(t.Context()).finish(t.Context(), served, false)
				if err != nil || sreReach(roster) != "live "+want {
					t.Fatalf("state read: %s (%v), want live %s", sreReach(roster), err, want)
				}
			}
			state("ses-1")
			testwait.Until(t, "the first roster store to wait for its row", func() (int, bool) {
				waiting := lockWaiters(t, database)
				return waiting, waiting == 1
			})
			forgetBuiltRoster(served)
			state("ses-2")
			served.rosters.mu.Lock()
			superseded := served.rosters.pending
			served.rosters.mu.Unlock()
			whole := startRosterRequest(t, handler, t.Context(), "/api/v1/agents")
			firstPage := startRosterRequest(t, handler, t.Context(), "/api/v2/agents")
			requireRosterReadersWaiting(t, served, 2, whole, firstPage)
			for next := 3; next <= 6; next++ {
				forgetBuiltRoster(served)
				state(fmt.Sprintf("ses-%d", next))
			}
			secondPage := startRosterRequest(t, handler, t.Context(), "/api/v2/agents")
			if got := lockWaiters(t, database); got != 1 {
				t.Fatalf("%d roster stores hold PostgreSQL connections, want only 1", got)
			}
			select {
			case <-superseded.stored:
				t.Fatal("a superseded answer completed before its successor was stored")
			default:
			}
			requireRosterReadersWaiting(t, served, 3, whole, firstPage, secondPage)
			if ending == "shutdown" {
				shutdown()
			} else {
				release()
			}
			testwait.Returns(t, "all roster storage work to end", served.detached.Wait)
			testwait.Receive(t, "the superseded answer's storage to end", superseded.stored)
			wholeResponse := testwait.Receive(t, "the whole list waiting behind storage", whole)
			for _, page := range []<-chan *httptest.ResponseRecorder{firstPage, secondPage} {
				response := testwait.Receive(t, "the page waiting behind storage", page)
				if ending == "stored" {
					requireAgentsPage(t, response, "after the newest queued answer", "ses-6")
				} else if response.Code != http.StatusServiceUnavailable || response.Header().Get("Retry-After") == "" {
					t.Fatalf("a page whose successor store %s answered %d: %s (Retry-After %q), want 503 with Retry-After",
						ending, response.Code, response.Body.String(), response.Header().Get("Retry-After"))
				}
			}
			requireWholeRoster(t, wholeResponse, "ses-6")
			if got := calls.Load(); got != 6 {
				t.Fatalf("the listener saw %d calls, want 6, with none started by page readers", got)
			}
			if ending != "shutdown" {
				stores := 0
				for _, statement := range statements.Statements()[before:] {
					if strings.Contains(statement.SQL, "insert into route_roster") {
						stores++
					}
				}
				if stores != 2 {
					t.Fatalf("six listener answers sent %d stores, want only the active and newest queued answers' 2", stores)
				}
			}
			if ending == "stored" {
				kept := requireStoredAnswer(t, database, []envoy.Session{
					{SessionID: "ses-6", Title: "worker", Roles: []string{"sre"}, State: envoy.StateLive},
				}, time.Time{})
				requireRosterKept(t, database, kept, "the newest queued answer")
			}
		})
	}
}

func TestAFailureTheStoreRefusesLeavesTheValidStoredAnswerAsTheProcessCopy(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	gate := make(chan struct{})
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		calls.Add(1)
		<-gate
		http.Error(w, "listener restarting", http.StatusServiceUnavailable)
	}))
	var once sync.Once
	release := func() { once.Do(func() { close(gate) }) }
	testcleanup.Add(t, listener.Close)
	testcleanup.Add(t, release)
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL, clock: clocktest.Held()})
	served.rosters.ttl, served.rosters.silenceTTL = pastTheRun, pastTheRun
	seedStoredAnswer(t, served, -time.Second)
	_, answerSent := storedRosterAnswer(t, served)
	waiting := startRosterRead(served)
	awaitCalls(t, &calls, 1)
	storedRosterExpiresIn(t, served, pastTheRun)
	release()
	if got := sreReach(receiveRoster(t, "the read whose fetch failed while the stored answer became valid", waiting)); got != "live ses-old" {
		t.Fatalf("the read answered %s, want the valid stored answer's live ses-old", got)
	}
	if kept := builtRouteRoster(served); !kept.answered || !kept.sent.Equal(answerSent) {
		t.Fatalf("the process keeps the answer sent at %s (answered %t), want the stored one sent at %s: each read would decode the stored sessions again", kept.sent, kept.answered, answerSent)
	}
	if got := sreReach(readRoster(t, served, t.Context())); got != "live ses-old" {
		t.Fatalf("the next read answered %s, want the stored live ses-old", got)
	}
	if answered, sent := storedRosterAnswer(t, served); !answered || !sent.Equal(answerSent) {
		t.Fatalf("the row holds answered=%t sent at %s, want the valid answer sent at %s", answered, sent, answerSent)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("the listener saw %d calls, want 1", got)
	}
}

func startStateRead(served *server) <-chan rosterRead {
	answer := make(chan rosterRead, 1)
	go func() {
		roster, err := served.sendRouteRoster(context.Background()).finish(context.Background(), served, false)
		answer <- rosterRead{roster: roster, err: err}
	}()
	return answer
}

func stateReach(t *testing.T, served *server) string {
	t.Helper()
	return sreReach(receiveRoster(t, "a state read to answer", startStateRead(served)))
}

func awaitRosterStorage(t *testing.T, served *server) {
	t.Helper()
	testwait.Returns(t, "the storage of the listener's answers to end", served.readWorkers.Wait)
}

func refuseRosterStores(t *testing.T, served *server) {
	t.Helper()
	execAll(t, served.deps.Store.Pool, "refuse each store of a listener answer", `
		create function refuse_roster_store() returns trigger language plpgsql as $$
		begin
			raise exception 'the test refuses to store a listener answer';
		end $$;
		create trigger refuse_roster_store before insert on route_roster
		for each row execute function refuse_roster_store()`)
}

func rosterStatementsSince(sent *storetest.SentStatements, from int) []string {
	var statements []string
	for _, statement := range sent.StatementsSince(from) {
		if strings.Contains(statement.SQL, "route_roster") {
			statements = append(statements, statement.SQL)
		}
	}
	return statements
}

func TestAStateReadThatJoinsAFetchAheadReadsTheStoredAnswerOnce(t *testing.T) {
	t.Parallel()
	listenerURL, calls, release := heldRosterListener(t)
	sent := &storetest.SentStatements{}
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store: storetest.SentStore(t, storetest.Open(t), sent), envoyURL: listenerURL, clock: clocktest.Held(),
	})
	served.rosters.ttl = aheadTTL
	seedStoredAnswer(t, served, withinTheLead)
	setLastFetch(served, aheadFetch)
	if got := stateReach(t, served); got != "live ses-old" {
		t.Fatalf("the state read within the lead read %s, want the stored answer's live ses-old", got)
	}
	awaitCalls(t, calls, 1)
	if early := rosterFetchInFlight(served); early == nil || early.ahead.IsZero() {
		t.Fatal("no fetch ahead is in flight while the listener holds a call, want the one the state read within the lead started")
	}
	expireStoredRoster(t, served)
	before := sent.StatementCount()
	joined := startStateRead(served)
	awaitRosterWaits(t, served, calls, 1)
	release()
	if got := sreReach(receiveRoster(t, "the state read that joined the fetch ahead to answer", joined)); got != "live ses-sre" {
		t.Fatalf("the state read that joined the fetch ahead read %s, want that fetch's live ses-sre", got)
	}
	awaitRosterStorage(t, served)
	if got, want := rosterStatementsSince(sent, before), []string{routeRosterQuery, storeRouteRosterQuery}; !slices.Equal(got, want) {
		t.Errorf("the state read and the fetch ahead it joined sent %q, want the read's one query and the fetch's store", got)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("the listener saw %d calls, want the fetch ahead's 1", got)
	}
}

func TestAStateReadTakesTheAnswerStoredAfterItsQueryWithNoStatementOrCall(t *testing.T) {
	t.Parallel()
	roster := &fakeRoster{}
	roster.set("ses-sre", "sre")
	sent := &storetest.SentStatements{}
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store: storetest.SentStore(t, storetest.Open(t), sent), envoyURL: rosterListenerURL(t, roster), clock: clocktest.Held(),
	})
	served.rosters.ttl = pastTheRun
	seedStoredAnswer(t, served, -time.Second)
	read := served.sendRouteRoster(t.Context())
	current := readRoster(t, served, t.Context())
	awaitRosterStorage(t, served)
	if got := sreReach(current); got != "live ses-sre" {
		t.Fatalf("the read that asked the listener behind the queued one read %s, want live ses-sre", got)
	}
	before := sent.StatementCount()
	got, err := read.finish(t.Context(), served, false)
	if err != nil || sreReach(got) != "live ses-sre" || !got.sent.Equal(current.sent) {
		t.Fatalf("the queued state read answered %s sent at %s (%v), want the live ses-sre stored after its query, sent at %s", sreReach(got), got.sent, err, current.sent)
	}
	awaitRosterStorage(t, served)
	if statements := rosterStatementsSince(sent, before); len(statements) != 0 {
		t.Errorf("the queued state read sent %q after its query, want no statement: the process holds the answer", statements)
	}
	if calls := roster.lookups.Load(); calls != 1 {
		t.Errorf("the listener saw %d calls, want 1", calls)
	}
}

func TestAnUnstoredFailureLeavesStateReadsTheUnstoredAnswerThatHolds(t *testing.T) {
	t.Parallel()
	for _, kept := range []struct {
		name string
		ttl  time.Duration
		want string
	}{
		{"the answer still holds", pastTheRun, "live ses-sre"},
		{"the answer has expired", 0, "unknown null"},
	} {
		t.Run(kept.name, func(t *testing.T) {
			t.Parallel()
			roster := &fakeRoster{}
			roster.set("ses-sre", "sre")
			_, _, served := cachedRouteStatusServer(t, roster)
			served.rosters.ttl, served.rosters.silenceTTL = pastTheRun, pastTheRun
			seedStoredAnswer(t, served, -time.Second)
			refuseRosterStores(t, served)
			if got := stateReach(t, served); got != "live ses-sre" {
				t.Fatalf("the first state read answered %s, want the listener's live ses-sre", got)
			}
			awaitRosterStorage(t, served)
			roster.down.Store(true)
			served.rosters.ttl = kept.ttl
			if failed := readRoster(t, served, t.Context()); failed.answered || failed.err == nil {
				t.Fatalf("the agents read with the listener down answered a roster (error %v), want its own call's failure", failed.err)
			}
			awaitRosterStorage(t, served)
			if got := stateReach(t, served); got != kept.want {
				t.Errorf("a state read after the failure answered %s, want %s", got, kept.want)
			}
			awaitRosterStorage(t, served)
			if calls := roster.lookups.Load(); calls != 2 {
				t.Errorf("the listener saw %d calls, want 2: the first state read's and the agents read's", calls)
			}
		})
	}
}

func TestAStateReadTakesNoAnswerThatExpiredAfterItsQuery(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		stored, expired bool
		want            string
		wantCalls       int32
	}{
		{"an unstored answer that still holds", false, false, "live ses-sre", 1},
		{"an unstored answer that has expired", false, true, "no_holder null", 2},
		{"a stored answer that still holds", true, false, "live ses-sre", 1},
		{"a stored answer that has expired", true, true, "no_holder null", 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.Held()
			roster := &fakeRoster{}
			roster.set("ses-sre", "sre")
			_, _, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: rosterListenerURL(t, roster), clock: fake})
			served.rosters.ttl = pastTheRun
			seedStoredAnswer(t, served, -time.Second)
			if !row.stored {
				refuseRosterStores(t, served)
			}
			held := served.sendRouteRoster(t.Context())
			if got := stateReach(t, served); got != "live ses-sre" {
				t.Fatalf("the state read behind the held one answered %s, want the listener's live ses-sre", got)
			}
			awaitRosterStorage(t, served)
			roster.end("ses-sre")
			if row.expired {
				fake.Advance(2 * served.rosters.ttl)
				expireStoredRoster(t, served)
			}
			got, err := held.finish(t.Context(), served, false)
			if err != nil || sreReach(got) != row.want {
				t.Errorf("the held state read answered %s (%v), want %s", sreReach(got), err, row.want)
			}
			awaitRosterStorage(t, served)
			if calls := roster.lookups.Load(); calls != row.wantCalls {
				t.Errorf("the listener saw %d calls, want %d", calls, row.wantCalls)
			}
		})
	}
}

func TestAFetchAheadIsStoredAsSentAtTheClockItsReadSaw(t *testing.T) {
	t.Parallel()
	for name, awaitStorage := range map[string]bool{"a state read": false, "a read that waits for storage": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			served, calls, release := heldRosterServer(t)
			served.rosters.ttl = aheadTTL
			answerSent := databaseNow(t, served.deps.Store.Pool).Add(-time.Hour)
			served.storeRouteRoster(t.Context(), answerSent, buildRouteRoster([]envoy.Session{
				{SessionID: "ses-old", Title: "worker", Roles: []string{"sre"}, State: envoy.StateLive},
			}))
			storedRosterExpiresIn(t, served, withinTheLead)
			setLastFetch(served, aheadFetch)
			read := served.sendRouteRoster(t.Context())
			if !read.sent.Equal(answerSent) {
				t.Fatalf("the read saw an answer sent at %s, want the seeded one sent at %s", read.sent, answerSent)
			}
			saw := answerSent.Add(time.Minute)
			read.now = saw
			got, err := read.finish(t.Context(), served, awaitStorage)
			if err != nil || sreReach(got) != "live ses-old" {
				t.Fatalf("the read within the lead answered %s (%v), want the stored answer's live ses-old", sreReach(got), err)
			}
			awaitCalls(t, calls, 1)
			early := rosterFetchInFlight(served)
			if early == nil || !early.ahead.Equal(answerSent) {
				t.Fatal("no fetch ahead of the seeded answer's expiry is in flight while the listener holds a call")
			}
			release()
			testwait.Receive(t, "the fetch ahead to be stored once the listener answered", early.stored)
			if sent, _ := storedRosterTimes(t, served); !sent.Equal(saw) {
				t.Fatalf("the fetch ahead is stored as sent at %s, want exactly %s, the database's clock its read saw", sent, saw)
			}
		})
	}
}

func TestAStateReadTakesTheNewestAnswerTheProcessHolds(t *testing.T) {
	t.Parallel()
	t.Run("before the read waits", func(t *testing.T) {
		t.Parallel()
		roster := &fakeRoster{}
		roster.set("ses-sre", "sre")
		_, _, served := cachedRouteStatusServer(t, roster)
		served.rosters.ttl = pastTheRun
		seedStoredAnswer(t, served, -time.Second)
		refuseRosterStores(t, served)
		held := served.sendRouteRoster(t.Context())
		if got := stateReach(t, served); got != "live ses-sre" {
			t.Fatalf("the state read behind the held one answered %s, want the listener's live ses-sre", got)
		}
		awaitRosterStorage(t, served)
		execAll(t, served.deps.Store.Pool, "store listener answers again", `drop trigger refuse_roster_store on route_roster`)
		newest := databaseNow(t, served.deps.Store.Pool)
		if _, stored := served.storeRouteRoster(t.Context(), newest, buildRouteRoster([]envoy.Session{
			{SessionID: "ses-new", Title: "worker", Roles: []string{"sre"}, State: envoy.StateLive},
		})); !stored {
			t.Fatal("the store refused the newer answer, want it stored beside the older unstored one")
		}
		got, err := held.finish(t.Context(), served, false)
		if err != nil || sreReach(got) != "live ses-new" || !got.sent.Equal(newest) {
			t.Errorf("the held state read answered %s sent at %s (%v), want the newest answer's live ses-new, sent at %s", sreReach(got), got.sent, err, newest)
		}
		awaitRosterStorage(t, served)
		if calls := roster.lookups.Load(); calls != 1 {
			t.Errorf("the listener saw %d calls, want the first state read's 1", calls)
		}
	})
	for _, row := range []struct {
		name    string
		fails   bool
		expires bool
		want    string
	}{
		{"while the ordinary fetch waits", false, false, "live ses-new"},
		{"while the ordinary fetch that fails waits", true, false, "live ses-new"},
		{"the newer answer expires while the ordinary fetch waits", false, true, "live ses-own"},
		{"the newer answer expires while the ordinary fetch that fails waits", true, true, "unknown null"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.Held()
			listener := newRosterListener(t)
			gate := make(chan struct{})
			var once sync.Once
			release := func() { once.Do(func() { close(gate) }) }
			testcleanup.Add(t, release)
			answer := func(w http.ResponseWriter) {
				<-gate
				if row.fails {
					http.Error(w, "the listener is restarting", http.StatusServiceUnavailable)
					return
				}
				_, _ = w.Write([]byte(`[{"session_id":"ses-own","title":"worker","roles":["sre"]}]`))
			}
			listener.answer.Store(&answer)
			_, _, _, served := newRegisteredTestServer(t, testServerOptions{
				envoyURL: listener.url, clock: fake, envoyTimeout: 4 * pastTheRun,
			})
			served.rosters.timeout = 4 * pastTheRun
			served.rosters.ttl = pastTheRun
			seedStoredAnswer(t, served, -time.Second)
			start := func() <-chan rosterRead {
				ctx, cancel := context.WithCancel(t.Context())
				answer := make(chan rosterRead, 1)
				done := make(chan struct{})
				go func() {
					defer close(done)
					roster, err := served.sendRouteRoster(ctx).finish(ctx, served, false)
					answer <- rosterRead{roster: roster, err: err}
				}()
				testcleanup.Add(t, func() {
					cancel()
					release()
					testwait.ReceiveInCleanup(t, "the state read to stop", done)
				})
				return answer
			}
			first := start()
			awaitCalls(t, &listener.calls, 1)
			joined := start()
			awaitRosterWaits(t, served, &listener.calls, 2)
			_, other := secondRouteStatusServer(t, served)
			storeAnswer(t, other, buildRouteRoster([]envoy.Session{
				{SessionID: "ses-new", Title: "worker", Roles: []string{"sre"}, State: envoy.StateLive},
			}), pastTheRun)
			newest := builtRouteRoster(other).sent
			if got := stateReach(t, served); got != "live ses-new" {
				t.Fatalf("the concurrent state read answered %s, want the newer stored answer's live ses-new", got)
			}
			if row.expires {
				fake.Advance(2 * served.rosters.ttl)
			}
			release()
			for name, answer := range map[string]<-chan rosterRead{"the fetch's starter": first, "the fetch's joiner": joined} {
				got := receiveRoster(t, name+" to choose the newest valid answer after its ordinary fetch", answer)
				if sreReach(got) != row.want {
					t.Errorf("%s answered %s sent at %s (listener error %v), want %s", name, sreReach(got), got.sent, got.err, row.want)
				}
				if !row.expires && !got.sent.Equal(newest) {
					t.Errorf("%s answered the roster sent at %s, want the newer valid answer sent at %s", name, got.sent, newest)
				}
			}
			awaitRosterStorage(t, served)
			if calls := listener.calls.Load(); calls != 1 {
				t.Errorf("the listener saw %d calls, want the one ordinary fetch", calls)
			}
		})
	}
}
