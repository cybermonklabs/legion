package api

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// fakeClockEpoch is where a case's clocktest fake starts: a fixed moment, so a case names each
// timer the code arms on it as an offset from this one (the keyed run bound, a renewal, a check's
// allowance, the near-copy gate's bound).
var fakeClockEpoch = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

// detachedWorkRuns reports whether srv's shutdown wait (server.detached) counts any work now:
// WaitContext on a context that has already ended answers that context's error while work runs,
// and nil at once when none does.
func detachedWorkRuns(srv *server) bool {
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	return srv.detached.WaitContext(ended) != nil
}

// keyedPostContext posts body to the rig's route on server as alice under key, under ctx: the
// request, the answer's head and its body all end when ctx does. It answers the status and body,
// or the client's own failure.
func keyedPostContext(ctx context.Context, server *httptest.Server, path, body, key string) (int, string, http.Header, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+path, strings.NewReader(body))
	if err != nil {
		return 0, "", nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "alice")
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	response, err := (&http.Client{}).Do(request)
	if err != nil {
		return 0, "", nil, err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	return response.StatusCode, string(answer), response.Header, err
}

// keyedReply is what keyedPostContext answered: the status, body and headers, or the client's
// failure.
type keyedReply struct {
	status int
	body   string
	header http.Header
	err    error
}

// keyedPostAnswered makes the HTTP call under the bound shared by the test's waits.
func keyedPostAnswered(t *testing.T, server *httptest.Server, path, body, key string) keyedReply {
	t.Helper()
	status, body, header, err := keyedPostContext(testwait.Context(t), server, path, body, key)
	return keyedReply{status: status, body: body, header: header, err: err}
}

// INFRA-258. A write the server takes longer to finish than its client waits still lands, once:
// the handler runs on past the client's giving up, and the client's repeat under its key is told
// the first run is still going (409 KEY_IN_FLIGHT), then answered the first run's own stored
// answer. Only after the server observes the client's cancellation and a repeat reports the run
// still in flight does the test release the first run. The fake holds the server's timers, so the
// run's renewal does not fire: just before the repeat the test checks the claim's lease, then
// stamps it at the database's now, as a renewal would, so the repeat reads it inside its window
// (contracts.IdempotencyLease).
func TestAKeyedWriteSlowerThanItsClientFinishesAndIsReplayed(t *testing.T) {
	t.Parallel()
	running := make(chan struct{})
	release, releaseOnce := heldUntilReleased(t)
	options := testServerOptions{clock: clocktest.New(fakeClockEpoch)}
	rig := newWritingRigWith(t, options, func(run int32, w http.ResponseWriter, r *http.Request, write rigWrite) {
		// Only the first run is held: a later run, which only a key the first run lost makes,
		// answers at once, so a repeat that ran it fails by its answer rather than waiting.
		if run == 1 {
			close(running)
			select {
			case <-release:
			case <-r.Context().Done():
			}
			if r.Context().Err() != nil {
				WriteJSON(w, http.StatusServiceUnavailable, errorBody{Code: "CUT_OFF", Error: "the run was cut off with its client"})
				return
			}
		}
		if err := write(r.Context(), nil); err != nil {
			t.Errorf("run %d's write: %v", run, err)
		}
		answerRun(run, w, r)
	})
	clientGone, served := make(chan struct{}), make(chan struct{})
	var first atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if first.CompareAndSwap(false, true) {
			context.AfterFunc(r.Context(), func() { close(clientGone) })
			defer close(served)
		}
		rig.handler.ServeHTTP(w, r)
	}))
	testcleanup.Add(t, server.Close)
	defer releaseOnce() // Do not leave the first handler held when server.Close runs on failure.

	ctx := testwait.Context(t)
	var beforeClaim time.Time
	if err := rig.database.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&beforeClaim); err != nil {
		t.Fatalf("read the database clock before claiming slow-press: %v", err)
	}
	client, giveUp := context.WithCancel(ctx)
	defer giveUp()
	firstReply := make(chan error, 1)
	go func() {
		_, _, _, err := keyedPostContext(client, server, "/test/a/writes", `{"n":1}`, "slow-press")
		firstReply <- err
	}()
	testwait.Receive(t, "the first attempt's run to start", running)
	giveUp()
	if err := testwait.Receive(t, "the first client to give up", firstReply); !errors.Is(err, context.Canceled) {
		t.Fatalf("the first client's error = %v, want cancellation while its handler was held", err)
	}
	testwait.Receive(t, "the client cancellation to reach the server", clientGone)
	leasedAt := requestKeyLeasedAt(t, ctx, rig, "slow-press")
	if leasedAt == nil || leasedAt.Before(beforeClaim) {
		t.Fatalf("the claim's leased_at for alice/slow-press = %v, want a timestamp at or after %v", leasedAt, beforeClaim)
	}
	setRequestKeyLeaseAge(t, rig, "slow-press", 0)
	repeat := keyedPostAnswered(t, server, "/test/a/writes", `{"n":1}`, "slow-press")
	if repeat.err != nil || repeat.status != http.StatusConflict || !strings.Contains(repeat.body, contracts.IdempotencyKeyInFlight) ||
		repeat.header.Get("Retry-After") != "1" {
		t.Fatalf("the repeat after the client gave up: %d %s (%v), want 409 %s: the first run is still going",
			repeat.status, repeat.body, repeat.err, contracts.IdempotencyKeyInFlight)
	}
	releaseOnce()
	testwait.Receive(t, "the first run to finish serving and save its answer", served)
	answer := keyedPostAnswered(t, server, "/test/a/writes", `{"n":1}`, "slow-press")
	if answer.err != nil {
		t.Fatalf("the repeat after the first run finished: %v", answer.err)
	}
	if answer.status != http.StatusCreated || answer.header.Get(contracts.IdempotencyReplayedHeader) != "?1" || !strings.Contains(answer.body, `"run":1`) {
		t.Fatalf("the repeat once the first run finished: %d %s replayed=%q, want the first run's 201 replayed",
			answer.status, answer.body, answer.header.Get(contracts.IdempotencyReplayedHeader))
	}
	if runs, writes := rig.runs.Load(), rig.writes(t); runs != 1 || len(writes) != 1 {
		t.Fatalf("the handler ran %d times and wrote %v, want once and one row", runs, writes)
	}
}

// A run that outlives its key's lease keeps the key: it renews the lease while it runs, so a repeat
// past the lease is still told the first run is going rather than taking the key over and making
// the write a second time. Only a run whose renewals stopped - its process died - is taken over.
// The test ages the lease in PostgreSQL and fires a renewal on the server's fake clock; the
// repeat reads the lease that renewal stamped, inside its window.
func TestARunningHandlerRenewsItsKeyPastTheLease(t *testing.T) {
	t.Parallel()
	release, releaseOnce := heldUntilReleased(t)
	running := make(chan struct{})
	fake := clocktest.New(fakeClockEpoch)
	rig := newKeyedRigWith(t, testServerOptions{clock: fake}, keyedRigPattern, func(run int32, w http.ResponseWriter, r *http.Request) {
		if run == 1 {
			close(running)
			<-release
		}
		answerRun(run, w, r)
	})
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.send(t, "a", nil, "alice", "long-run") }()
	testwait.Receive(t, "the first run to start", running)
	lapseRequestKeyLease(t, rig, "long-run")
	renewal := fakeClockEpoch.Add(keyedLeaseRenewal)
	fake.AwaitArmedAt(t, "the first lease renewal", renewal)
	ctx := testwait.Context(t)
	var since time.Time
	if err := rig.database.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&since); err != nil {
		t.Fatalf("read the database clock before renewal: %v", err)
	}
	fake.Set(renewal)
	testwait.Until(t, "a lease stamped by the renewal after the old lease lapsed", func() (*time.Time, bool) {
		leased := requestKeyLeasedAt(t, ctx, rig, "long-run")
		return leased, leased != nil && !leased.Before(since)
	})
	repeat := rig.send(t, "a", nil, "alice", "long-run")
	if code, _ := refusalOf(t, repeat); repeat.Code != http.StatusConflict || code != contracts.IdempotencyKeyInFlight {
		t.Fatalf("a repeat past the lease while the first run renews it: status=%d body=%s, want 409 %s",
			repeat.Code, repeat.Body.String(), contracts.IdempotencyKeyInFlight)
	}
	releaseOnce()
	first := awaitResponse(t, answered)
	if after := rig.send(t, "a", nil, "alice", "long-run"); !replayed(after) || after.Body.String() != first.Body.String() {
		t.Fatalf("the repeat once the first run answered: replayed=%v body=%s, want %s", replayed(after), after.Body.String(), first.Body.String())
	}
	if runs := rig.runs.Load(); runs != 1 {
		t.Fatalf("the handler ran %d times, want once", runs)
	}

	// A holder whose renewals stopped - its process gone - is taken over once its lease lapses.
	dead := httptest.NewRequest(http.MethodPost, "/test/a/writes", nil)
	dead.Header.Set("Content-Type", "application/json")
	dead.SetPathValue("thing", "a")
	holdRequestKey(t, rig.database, heldKey{login: "alice", key: "dead-run", request: dead, pattern: keyedRigPattern})
	if inside := rig.send(t, "a", nil, "alice", "dead-run"); inside.Code != http.StatusConflict {
		t.Fatalf("a repeat inside a dead holder's lease: status=%d body=%s, want 409", inside.Code, inside.Body.String())
	}
	lapseRequestKeyLease(t, rig, "dead-run")
	if takeover := rig.send(t, "a", nil, "alice", "dead-run"); takeover.Code != http.StatusCreated || replayed(takeover) {
		t.Fatalf("a repeat once the dead holder's lease lapsed: status=%d body=%s, want the request run", takeover.Code, takeover.Body.String())
	}
}

// lapseRequestKeyLease puts a lease one second past the production lease duration.
func lapseRequestKeyLease(t *testing.T, rig *keyedRig, key string) {
	t.Helper()
	setRequestKeyLeaseAge(t, rig, key, contracts.IdempotencyLease+time.Second)
}

// setRequestKeyLeaseAge sets leased_at to age before the database's now(), which judges expiry.
// It refuses a negative age: a lease staged ahead would keep its window open whatever the
// product checks, so each repeat reads a lease the window can end.
func setRequestKeyLeaseAge(t *testing.T, rig *keyedRig, key string, age time.Duration) {
	t.Helper()
	if age < 0 {
		t.Fatalf("set the age of the lease for %s: %v would stage it ahead of the database's now()", key, age)
	}
	tag, err := rig.database.Pool.Exec(testwait.Context(t), `
		update request_keys set leased_at = now() - make_interval(secs => $2)
		where login = 'alice' and idempotency_key = $1 and leased_at is not null`, key, age.Seconds())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("set the age of the lease for %s: %v (%d rows)", key, err, tag.RowsAffected())
	}
}

// requestKeyLeasedAt reads leased_at of alice's key on ctx, which the caller holds, so a wait that
// polls it adds no cleanup at each read.
func requestKeyLeasedAt(t *testing.T, ctx context.Context, rig *keyedRig, key string) *time.Time {
	t.Helper()
	var leased *time.Time
	if err := rig.database.Pool.QueryRow(ctx, `
		select leased_at from request_keys where login = 'alice' and idempotency_key = $1
	`, key).Scan(&leased); err != nil {
		t.Fatalf("read the lease of the key %s: %v", key, err)
	}
	return leased
}

// The handler's context is the server's, not the client's: the client's cancellation mid-run does
// not reach it. The fake clock ends the handler's context at contracts.IdempotencyRunLimit.
func TestAKeyedHandlerRunsUnderTheServersOwnBound(t *testing.T) {
	t.Parallel()
	running := make(chan context.Context, 1)
	proceed, release := heldUntilReleased(t)
	fake := clocktest.New(fakeClockEpoch)
	rig := newKeyedRigWith(t, testServerOptions{clock: fake}, keyedRigPattern, func(run int32, w http.ResponseWriter, r *http.Request) {
		running <- r.Context()
		<-proceed
		answerRun(run, w, r)
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/test/a/writes", bytes.NewReader([]byte("{}")))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "alice")
	request.Header.Set(contracts.IdempotencyKeyHeader, "bounded")
	response := httptest.NewRecorder()
	served := make(chan struct{})
	go func() {
		defer close(served)
		rig.handler.ServeHTTP(response, request)
	}()
	run := testwait.Receive(t, "the keyed handler's run context", running)
	bound := fakeClockEpoch.Add(contracts.IdempotencyRunLimit)
	fake.AwaitArmedAt(t, "the handler's own run bound", bound)
	cancel()
	fake.Set(bound.Add(-time.Nanosecond))
	if err := run.Err(); err != nil {
		t.Fatalf("run context after client cancellation and before the run bound: %v", err)
	}
	fake.Set(bound)
	if err := run.Err(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("run context at the run bound: %v, want deadline exceeded", err)
	}
	release()
	testwait.Receive(t, "the handler to answer after client cancellation", served)
	if response.Code != http.StatusCreated {
		t.Fatalf("run whose client went away: status=%d body=%s, want the handler's 201",
			response.Code, response.Body.String())
	}
}

// A keyed handler still running is part of the server's background work: shutdown's wait does not
// return before it does. While the handler is held, the work is counted and a wait on it is parked;
// once the handler alone is let go, the wait returns, so nothing else was counted.
func TestTheBackgroundWaitWaitsForARunningKeyedHandler(t *testing.T) {
	t.Parallel()
	release, releaseOnce := heldUntilReleased(t)
	running := make(chan struct{})
	rig := newKeyedRig(t, func(run int32, w http.ResponseWriter, r *http.Request) {
		close(running)
		<-release
		answerRun(run, w, r)
	})
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.send(t, "a", nil, "alice", "draining") }()
	testwait.Receive(t, "the keyed handler to start", running)
	if !detachedWorkRuns(rig.server) {
		t.Fatal("the server's background work counts nothing while the keyed handler is held; want the handler counted")
	}
	waited := waitParkedIn(t, "the wait on the server's background work", rig.server.detached.Wait,
		"duty.(*Work).Wait", "the keyed handler was still held")
	releaseOnce()
	awaitResponse(t, answered)
	testwait.Receive(t, "the background wait to return once the handler answered", waited)
}

// The server's background work (duty.Work) waits until nothing runs, however work starts and ends
// around the wait: work that starts while it waits, which a sync.WaitGroup forbids, is waited for
// too. The synctest bubble lets the waiter run before the test starts more work, and moves its
// clock on by contracts.IdempotencyRunLimit before it reads for an early return, so a wait that
// gave up at a bound of its own shorter than that would have returned by then. Only synctest.Wait
// and a select follow, so no shared wait meets the moved clock.
func TestTheBackgroundWaitWaitsForWorkStartedWhileItWaits(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		var work duty.Work
		work.Wait()
		work.Begin(1)
		waited := make(chan struct{})
		go func() {
			work.Wait()
			close(waited)
		}()
		synctest.Wait()
		work.Begin(1)
		work.Done()
		testwait.Idle(t, contracts.IdempotencyRunLimit, "duty.Work arms no timer, and among the work it waits for is a keyed handler's run past its client, which IdempotencyRunLimit ends: a wait that gave up at a bound of its own shorter than that would return under a run still inside its limit")
		select {
		case <-waited:
			t.Fatal("the wait returned with work still running")
		default:
		}
		work.Done()
		synctest.Wait()
		select {
		case <-waited:
		default:
			t.Fatal("the wait did not return once all work ended")
		}
	})
}

// The slow-write test hook delays every keyed run of the method and path it was armed for, on the
// handler's own context and the server's clock, until the delay runs out or the route is disarmed.
// It is mounted only under test hooks. A run whose context ends during the delay never reaches its
// handler.
func TestTheSlowWriteHookDelaysEveryKeyedRunOfItsPath(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(fakeClockEpoch)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{testHooks: true, clock: fake})
	issue := createTestIssue(t, handler, "SLOW", "Slow writes")
	path := "/api/v1/issues/" + issue + "/comments"
	for name, body := range map[string]map[string]any{
		"a method that takes no key": {"method": "PUT", "path": path, "delay_ms": 10},
		"a path that is not a path":  {"method": "POST", "path": "comments", "delay_ms": 10},
		"a negative delay":           {"method": "POST", "path": path, "delay_ms": -1},
		"an unknown field":           {"method": "POST", "path": path, "delay_ms": 10, "once": true},
	} {
		if refused := dispatchRequest(t, handler, http.MethodPost, "/api/v1/writes/_test/slow", body, "alice"); refused.Code != http.StatusBadRequest {
			t.Errorf("%s: status=%d body=%s, want 400", name, refused.Code, refused.Body.String())
		}
	}
	arm := func(delay int) {
		t.Helper()
		if armed := dispatchRequest(t, handler, http.MethodPost, "/api/v1/writes/_test/slow",
			map[string]any{"method": "POST", "path": path, "delay_ms": delay}, "alice"); armed.Code != http.StatusOK {
			t.Fatalf("arm %d ms: status=%d body=%s", delay, armed.Code, armed.Body.String())
		}
	}
	const delay = 700 * time.Millisecond
	arm(int(delay.Milliseconds()))
	route := http.MethodPost + " " + path
	for _, key := range []string{"slow-1", "slow-2"} {
		_, before := served.slowWriteRunsOn(route)
		due := fake.Now().Add(delay)
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			answered <- keyedRequest(t, handler, http.MethodPost, path, map[string]any{"body": key}, "alice", key)
		}()
		fake.AwaitArmedAt(t, key+"'s slow-write delay", due)
		select {
		case early := <-answered:
			t.Fatalf("%s answered inside the armed delay: status=%d body=%s", key, early.Code, early.Body.String())
		default:
		}
		fake.Set(due)
		if created := testwait.Receive(t, key+" to finish once its delay ends", answered); created.Code != http.StatusCreated {
			t.Fatalf("%s: status=%d body=%s, want 201", key, created.Code, created.Body.String())
		}
		if _, after := served.slowWriteRunsOn(route); after-before != delay {
			t.Fatalf("%s's recorded delay = %v, want %v on the server clock", key, after-before, delay)
		}
	}
	// Cancel the handler context after the direct hook has entered its delay.
	cutClock := clocktest.New(fakeClockEpoch)
	direct := directServer(Deps{TestHooksEnabled: true, Clock: cutClock})
	direct.slowWrites.Store(http.MethodPost+" /cut", &slowWriteArm{delay: time.Minute, released: make(chan struct{})})
	reached := false
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cut := httptest.NewRecorder()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		direct.slowedByTestHook(func(http.ResponseWriter, *http.Request) { reached = true })(cut,
			httptest.NewRequestWithContext(ctx, http.MethodPost, "/cut", nil))
	}()
	cutClock.AwaitArmedAt(t, "the direct hook's delay before cancellation", fakeClockEpoch.Add(time.Minute))
	cancel()
	testwait.Receive(t, "the cancelled hook to finish", returned)
	if runs, _ := direct.slowWriteRunsOn(http.MethodPost + " /cut"); runs != 1 {
		t.Fatalf("the hook recorded %d cancelled runs, want 1", runs)
	}
	if reached || cut.Code != http.StatusServiceUnavailable {
		t.Fatalf("a run cut off inside the delay: reached=%v status=%d, want 503 with the handler never run", reached, cut.Code)
	}
	armedRuns, armedWaited := served.slowWriteRunsOn(route)
	if armedRuns != 2 {
		t.Fatalf("the hook delayed %d runs of %s, waiting %v altogether, want the two armed runs",
			armedRuns, route, armedWaited)
	}
	// A run held on a delay that has not run out goes on to its handler once its route is
	// disarmed, with the fake clock where it was: a disarm ends the waits it held.
	const held = 5 * time.Minute
	arm(int(held.Milliseconds()))
	heldDue := fake.Now().Add(held)
	releasedRun := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		releasedRun <- keyedRequest(t, handler, http.MethodPost, path, map[string]any{"body": "held"}, "alice", "held")
	}()
	fake.AwaitArmedAt(t, "the held run's slow-write delay", heldDue)
	arm(0)
	if created := testwait.Receive(t, "the held run to finish once its route is disarmed", releasedRun); created.Code != http.StatusCreated {
		t.Fatalf("a held run once disarmed: status=%d body=%s, want 201", created.Code, created.Body.String())
	}
	armedRuns, armedWaited = served.slowWriteRunsOn(route)
	if armedRuns != 3 {
		t.Fatalf("the hook delayed %d runs of %s, want the two armed runs and the released one", armedRuns, route)
	}
	if delay, stillArmed := served.slowWrites.Load(route); stillArmed {
		t.Fatalf("%s is still armed for %v after delay_ms 0, want it disarmed", route, delay)
	}
	// The disarmed request returns without the test moving the fake clock.
	if created := keyedRequest(t, handler, http.MethodPost, path, map[string]any{"body": "disarmed"}, "alice", "fast"); created.Code != http.StatusCreated {
		t.Fatalf("a run once disarmed: status=%d body=%s, want 201", created.Code, created.Body.String())
	}
	if runs, waited := served.slowWriteRunsOn(route); runs != armedRuns {
		t.Fatalf("the disarmed run went through the hook's delay: %s is at %d runs having waited %v, want the %d armed runs' %v untouched",
			route, runs, waited, armedRuns, armedWaited)
	}
	var comments int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from comments where issue_key = $1`, issue).Scan(&comments); err != nil {
		t.Fatal(err)
	}
	if comments != 4 {
		t.Fatalf("the issue holds %d comments, want the four keyed runs'", comments)
	}

	// Keep a fully configured server, but reuse this test's database for the route absence check.
	plain, _, _ := newTestServer(t, testServerOptions{store: database})
	if response := dispatchRequest(t, plain, http.MethodPost, "/api/v1/writes/_test/slow",
		map[string]any{"method": "POST", "path": path, "delay_ms": 10}, "alice"); response.Code != http.StatusNotFound {
		t.Fatalf("the hook without DISPATCH_TEST_HOOKS: status=%d, want 404", response.Code)
	}
}

// countingBody is a request body that counts what is read from it.
type countingBody struct {
	io.Reader
	read atomic.Int64
}

func (b *countingBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	b.read.Add(int64(n))
	return n, err
}

// INFRA-258. A repeat of a keyed write whose first request still
// runs is never spooled: the key is looked up by its login and key before the body is read, so a
// slow upload's repeats - the page asks again about once a second - are never written to disk again
// only to be told to wait. Its body is read to its end, discarded and written only to the digest it
// is judged by once it has arrived (TestARepeatFoundInFlightIsJudgedOnceItsBodyHasArrived); here
// the first still runs, so it is 409 KEY_IN_FLIGHT. With the temporary directory gone, a spool
// would answer 500.
func TestAnInFlightRepeatIsJudgedWithoutSpoolingItsBody(t *testing.T) {
	// Not parallel: it sets the environment variable TMPDIR of the whole process (t.Setenv in
	// unspooled).
	const pattern = "/api/v1/issues/{key}/artifacts"
	rig := newKeyedRigAt(t, pattern, answerRun)
	body := `{"name":"big.bin","content":"` + strings.Repeat("a", 2<<20) + `"}`
	first := httptest.NewRequest(http.MethodPost, "/api/v1/issues/UP-1/artifacts", strings.NewReader(body))
	first.Header.Set("Content-Type", "application/json")
	first.SetPathValue("key", "UP-1")
	holdRequestKey(t, rig.database, heldKey{login: "alice", key: "slow-upload", request: first, pattern: pattern})

	sent := &countingBody{Reader: strings.NewReader(body)}
	repeat := httptest.NewRequest(http.MethodPost, "/api/v1/issues/UP-1/artifacts", sent)
	repeat.Header.Set("Content-Type", "application/json")
	repeat.Header.Set("X-Dispatch-User", "alice")
	repeat.Header.Set(contracts.IdempotencyKeyHeader, "slow-upload")
	response := httptest.NewRecorder()
	unspooled(t, func() { rig.handler.ServeHTTP(response, repeat) })
	if code, _ := refusalOf(t, response); response.Code != http.StatusConflict || code != contracts.IdempotencyKeyInFlight ||
		response.Header().Get("Retry-After") != "1" || response.Header().Get(contracts.IdempotencyKeyHeader) != "slow-upload" {
		t.Fatalf("a repeat while the first upload runs: status=%d headers=%v body=%s, want 409 %s naming its key, unspooled",
			response.Code, response.Header(), response.Body.String(), contracts.IdempotencyKeyInFlight)
	}
	if read := sent.read.Load(); read != int64(len(body)) {
		t.Fatalf("the repeat was judged with %d of its %d bytes read, want all of them", read, len(body))
	}
	if runs := rig.runs.Load(); runs != 0 {
		t.Fatalf("the handler ran %d times, want none", runs)
	}
}

// A client that gives up while its key is being claimed leaves the claim to finish: the claim's
// statements run on a context the client's cancellation does not reach, so a claim the database
// made is never left in flight with no handler behind it, holding every repeat at KEY_IN_FLIGHT
// for a lease. Here the claim waits behind another transaction's hold on the key, the client gives
// up meanwhile, and once the hold goes the request is claimed, run once and answered under its key.
// The keyed layer runs on a connection of its own (newKeyedRigOnOneConnection), so the wait below
// watches the claim's backend alone (storetest.WaitForQueuedBehind): the client gives up only once
// that claim has queued behind the hold, and no other session queued there is taken for it.
func TestAKeyedClaimFinishesWhenItsClientGivesUpDuringIt(t *testing.T) {
	t.Parallel()
	rig, claimPID := newKeyedRigOnOneConnection(t, answerRun)
	ctx := context.Background()
	hold, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = hold.Rollback(ctx) })
	if _, err := hold.Exec(ctx, `
		insert into request_keys (login, idempotency_key, request_digest, method, path)
		values ('alice', 'cut-claim', 'held', 'POST', '/test/a/writes')
	`); err != nil {
		t.Fatalf("hold the key: %v", err)
	}
	client, giveUp := context.WithCancel(ctx)
	defer giveUp()
	request := httptest.NewRequestWithContext(client, http.MethodPost, "/test/a/writes", strings.NewReader("{}"))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "alice")
	request.Header.Set(contracts.IdempotencyKeyHeader, "cut-claim")
	response := httptest.NewRecorder()
	served := make(chan struct{})
	go func() {
		defer close(served)
		rig.handler.ServeHTTP(response, request)
	}()
	if _, early := storetest.WaitForQueuedBehind(t, hold, claimPID, served); early {
		t.Fatalf("the request finished (status=%d body=%s) before its claim queued behind the hold on its key", response.Code, response.Body.String())
	}
	giveUp()
	testwait.Span(t, 300*time.Millisecond, "pgx delivers a context cancellation by setting the statement's connection deadline asynchronously. "+
		"No state exposes that deadline, no later test action is ordered after it, and synctest cannot reach the PostgreSQL socket.")
	if err := hold.Rollback(ctx); err != nil {
		t.Fatalf("release the hold: %v", err)
	}
	testwait.Receive(t, "the request to finish once the hold on its key was released", served)
	if response.Code != http.StatusCreated || rig.runs.Load() != 1 {
		t.Fatalf("a request whose client gave up mid-claim: status=%d body=%s, ran %d times; want it claimed, run once and answered",
			response.Code, response.Body.String(), rig.runs.Load())
	}
	var status *int
	if err := rig.database.Pool.QueryRow(ctx,
		`select status from request_keys where login = 'alice' and idempotency_key = 'cut-claim'`).Scan(&status); err != nil {
		t.Fatalf("read the key: %v", err)
	}
	if status == nil || *status != http.StatusCreated {
		t.Fatalf("the key holds status %v, want the run's 201 kept for its repeats", status)
	}
}

// renewalStopClock reports when the renewal ticker stops. A timer that has fired is absent
// from Fake.Armed even if the renewal SQL is still running, so that snapshot alone cannot
// tell the test when it is safe to age the lease.
type renewalStopClock struct {
	*clocktest.Fake
	stopped func()
}

func (c renewalStopClock) NewTimer(d time.Duration) clock.Timer {
	timer := c.Fake.NewTimer(d)
	if d == keyedLeaseRenewal {
		return renewalStopTimer{Timer: timer, stopped: c.stopped}
	}
	return timer
}

type renewalStopTimer struct {
	clock.Timer
	stopped func()
}

func (t renewalStopTimer) Stop() bool {
	wasArmed := t.Timer.Stop()
	t.stopped()
	return wasArmed
}

// A handler that runs on past its limit - its context ended and it did not stop - holds its key no
// longer: the lease is renewed until the limit and no further, so once it lapses a repeat is
// answered as one whose holder died, here taking over a key the run made nothing under, rather than
// told KEY_IN_FLIGHT for as long as the handler ignores its context. Drive each renewal
// on the fake clock and wait for the ticker to stop before aging the lease in PostgreSQL.
func TestARunPastItsLimitStopsRenewingItsLease(t *testing.T) {
	t.Parallel()
	release, releaseOnce := heldUntilReleased(t)
	runContext := make(chan context.Context, 1)
	fake := clocktest.New(fakeClockEpoch)
	stopped := make(chan struct{})
	options := testServerOptions{clock: renewalStopClock{Fake: fake, stopped: sync.OnceFunc(func() { close(stopped) })}}
	rig := newKeyedRigWith(t, options, keyedRigPattern, func(run int32, w http.ResponseWriter, r *http.Request) {
		if run == 1 {
			runContext <- r.Context()
			<-release
		}
		answerRun(run, w, r)
	})
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.send(t, "a", nil, "alice", "overrun") }()
	run := testwait.Receive(t, "the first handler's run context", runContext)
	bound := fakeClockEpoch.Add(contracts.IdempotencyRunLimit)
	fake.AwaitArmedAt(t, "the handler's run bound", bound)
	for tick := fakeClockEpoch.Add(keyedLeaseRenewal); !tick.After(bound); tick = tick.Add(keyedLeaseRenewal) {
		if tick.Equal(bound) {
			fake.AwaitArmedCountAt(t, "the run bound and the renewal due with it", tick, 2)
		} else {
			fake.AwaitArmedAt(t, "the next renewal after the preceding statement finished", tick)
		}
		fake.Set(tick)
	}
	// Also reach the bound if the renewal interval does not divide it evenly.
	fake.Set(bound)
	if err := run.Err(); err != context.DeadlineExceeded {
		t.Fatalf("run context at its bound: %v, want deadline exceeded", err)
	}
	// The select may take a renewal that becomes ready at the bound. Stopping the ticker
	// proves the loop has finished any such SQL before the test ages the lease.
	testwait.Receive(t, "the renewal ticker to stop while the original handler remains held", stopped)
	if armed := fake.Armed(); len(armed) != 0 {
		t.Fatalf("after the run bound and ticker stop, timers remain armed: %v", armed)
	}
	lapseRequestKeyLease(t, rig, "overrun")
	takeover := rig.send(t, "a", nil, "alice", "overrun")
	if takeover.Code != http.StatusCreated || replayed(takeover) || !strings.Contains(takeover.Body.String(), `"run":2`) {
		t.Fatalf("a repeat a lease past the run's limit: status=%d body=%s, want the key taken over and run again",
			takeover.Code, takeover.Body.String())
	}
	releaseOnce()
	awaitResponse(t, answered)
}

// settleDocumentNow triggers settlement through the document service's hook and waits through
// the shared wait for the pending row to disappear. Callers set a settle delay past the run.
func settleDocumentNow(t *testing.T, documents *docs.Service, database *store.Store, artifactID string) {
	t.Helper()
	documents.SettleNow(artifactID)
	ctx := testwait.Context(t)
	testwait.Until(t, "the document's settlement to clear its pending row", func() (bool, bool) {
		var pending bool
		if err := database.Pool.QueryRow(ctx, `
			select exists (select 1 from doc_settlements_pending where artifact_id = $1)
		`, artifactID).Scan(&pending); err != nil {
			t.Fatalf("read the document's pending settlement: %v", err)
		}
		return pending, !pending
	})
}

// A keyed close whose settlement, before its transaction, waits on a lock ends at the keyed run's
// bound (IdempotencyRunLimit), as every keyed handler does, and releases its key, so the repeat runs it
// once the lock is free. The close settles the issue's documents before its transaction and
// sweeps them after it (the next test), on a context that must outlive the client; a keyed
// request's context already does, and context.WithoutCancel on it dropped the bound with the
// cancellation, so a close held on the issue's owner lock kept its background-work slot, and the
// shutdown's wait for it, as long as that lock stayed held.
func TestAKeyedCloseWhoseSettlementIsHeldOnTheIssuesOwnerLockEndsAtItsRunsBound(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(fakeClockEpoch)
	handler, database, deps := newTestServer(t, testServerOptions{clock: fake, settle: pastTheRun})
	issue := createInteractionIssue(t, handler, "TEST", "Closed while its owner lock is held", "Context\n")
	settleDocumentNow(t, deps.Docs.(*docs.Service), database, issue.PrimaryArtifactID)
	ctx := context.Background()
	// The spec owes a settlement, which the close runs before its own transaction, and another
	// writer holds the issue's owner lock, which that settlement's transaction waits for: an
	// issue's document is owned by the issue (store.IssueOwner), and every writer of an owner takes
	// that lock in its read phase, before it writes anything (INFRA-636).
	if _, err := database.Pool.Exec(ctx,
		`insert into doc_settlements_pending (artifact_id) values ($1)`, issue.PrimaryArtifactID); err != nil {
		t.Fatalf("mark the spec owed a settlement: %v", err)
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder's transaction: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := store.LockOwner(ctx, holder, store.IssueOwner(issue.Key)); err != nil {
		t.Fatalf("hold the issue's owner lock: %v", err)
	}

	// The close runs on a server of its own whose document service is one of a single connection
	// (oneConnectionDocs), so the wait watches the backend of the close's settlement queue behind
	// the holder (storetest.WaitForQueuedBehind), and no other backend queued on the issue's owner
	// lock is taken for it.
	settler, settlePID := oneConnectionDocs(t, deps)
	closeDeps := deps
	closeDeps.Docs = settler
	closeHandler, _ := oneConnectionHandler(t, closeDeps)
	closing := map[string]any{"status": "done"}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- keyedRequest(t, closeHandler, http.MethodPatch, "/api/v1/issues/"+issue.Key, closing, "alice", "close-held")
	}()
	if response, early := storetest.WaitForQueuedBehind(t, holder, settlePID, answered); early {
		t.Fatalf("the close answered status=%d body=%s before its settlement queued behind the issue's owner lock",
			response.Code, response.Body.String())
	}
	bound := fakeClockEpoch.Add(contracts.IdempotencyRunLimit)
	fake.AwaitArmedAt(t, "the close's run bound", bound)
	fake.Set(bound)
	// The owner lock is still held, so a close its run's bound did not end never answers.
	if response := testwait.Receive(t, "the close held on the issue's owner lock to end at its run's bound", answered); response.Code < http.StatusInternalServerError {
		t.Fatalf("a close held past its run's bound: status=%d body=%s, want a 5xx that releases its key",
			response.Code, response.Body.String())
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the issue's owner lock: %v", err)
	}
	var open bool
	if err := database.Pool.QueryRow(ctx,
		`select closed_at is null from issues where key = $1`, issue.Key).Scan(&open); err != nil {
		t.Fatalf("read the issue: %v", err)
	}
	if !open {
		t.Fatal("the close that ended at its bound closed the issue")
	}
	repeat := keyedRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, closing, "alice", "close-held")
	if repeat.Code != http.StatusOK || replayed(repeat) {
		t.Fatalf("the repeat once the owner lock is free: status=%d body=%s, want the key released and the close run",
			repeat.Code, repeat.Body.String())
	}
}

// closeCommitHold is the document service with a pause between a close's commit and its sweep: the
// sweep's own Join, the first document call it makes, which comes once the close's transaction has
// committed and before the sweep takes the issue's owner lock (sweepClosedIssueAsksTx), closes committed
// and returns only once release is closed. The close's own transaction joins first, and that join
// passes straight through: the count of joins since the hold was installed is what tells the two
// apart, and only the sweep's pauses.
type closeCommitHold struct {
	docs.API
	joins     atomic.Int32
	committed chan struct{}
	release   chan struct{}
}

func (h *closeCommitHold) Join(ctx context.Context, tx pgx.Tx) (context.Context, *docs.Ledger) {
	if h.joins.Add(1) == 2 {
		close(h.committed)
		<-h.release
	}
	return h.API.Join(ctx, tx)
}

// A keyed close whose sweep, after its commit, waits on the issue's owner lock ends at the keyed
// run's bound too, and answers the close it committed. The sweep takes that lock in a transaction
// of its own (sweepClosedIssueAsksTx); on context.WithoutCancel of the keyed request's context it
// waited for as long as another writer held the lock, past the bound, holding the keyed run's
// background-work slot all the while. The close runs on a server of its own whose store is one
// connection (oneConnectionHandler), so the wait watches the backend of its sweep queue behind the
// holder (storetest.WaitForQueuedBehind), and no other backend queued on the issue's owner lock
// is taken for it.
func TestAKeyedCloseWhoseSweepIsHeldOnTheIssuesOwnerLockEndsAtItsRunsBound(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(fakeClockEpoch)
	handler, database, deps := newTestServer(t, testServerOptions{clock: fake, settle: pastTheRun})
	issue := createInteractionIssue(t, handler, "TEST", "Swept while its row is held", "Context\n")
	settleDocumentNow(t, deps.Docs.(*docs.Service), database, issue.PrimaryArtifactID)
	ctx := context.Background()
	// Installed once the issue is seeded and settled, so the close's own transaction is the first
	// write to join the document service through the hold and its sweep the second.
	hold := &closeCommitHold{API: deps.Docs, committed: make(chan struct{}), release: make(chan struct{})}
	closeDeps := deps
	closeDeps.Docs = hold
	closeHandler, closePID := oneConnectionHandler(t, closeDeps)
	// Registered after the close server's cleanups, so it runs before them: a failure below lets
	// the held sweep go on.
	releaseHold := sync.OnceFunc(func() { close(hold.release) })
	testcleanup.Add(t, releaseHold)

	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- keyedRequest(t, closeHandler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"status": "done"}, "alice", "close-swept")
	}()
	testwait.Receive(t, "the close to commit", hold.committed)
	// Another writer takes the issue's owner lock between the close's commit and its sweep.
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		releaseHold()
		t.Fatalf("begin the holder's transaction: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := store.LockOwner(ctx, holder, store.IssueOwner(issue.Key)); err != nil {
		releaseHold()
		t.Fatalf("hold the issue's owner lock: %v", err)
	}
	releaseHold()
	if response, early := storetest.WaitForQueuedBehind(t, holder, closePID, answered); early {
		t.Fatalf("the close answered status=%d body=%s before its sweep queued behind the issue's owner lock",
			response.Code, response.Body.String())
	}
	bound := fakeClockEpoch.Add(contracts.IdempotencyRunLimit)
	fake.AwaitArmedAt(t, "the close's run bound", bound)
	fake.Set(bound)
	// The owner lock is still held, so a sweep its run's bound did not end never lets the close answer.
	if response := testwait.Receive(t, "the close whose sweep is held on the issue's owner lock to answer at its run's bound", answered); response.Code != http.StatusOK {
		t.Fatalf("a close whose sweep ended at its run's bound: status=%d body=%s, want the committed close's 200",
			response.Code, response.Body.String())
	}
	var closed bool
	if err := database.Pool.QueryRow(ctx,
		`select closed_at is not null from issues where key = $1`, issue.Key).Scan(&closed); err != nil {
		t.Fatalf("read the issue: %v", err)
	}
	if !closed {
		t.Fatal("the close whose sweep ended at its bound left the issue open")
	}
}
