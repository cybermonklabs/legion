//go:build testhooks

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
	direct := directServer(Deps{TestHooks: TestHooks{Enabled: true}, Clock: cutClock})
	direct.hooks.slowWrites.Store(http.MethodPost+" /cut", &slowWriteArm{delay: time.Minute, released: make(chan struct{})})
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
	if delay, stillArmed := served.hooks.slowWrites.Load(route); stillArmed {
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
		t.Fatalf("the hook without Deps.TestHooks.Enabled: status=%d, want 404", response.Code)
	}
}
