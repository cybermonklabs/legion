//go:build testhooks

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const joinHeldAfterTheWrite = time.Second

type heldInterruptStream struct {
	agentstream.Source
	entered, release, returned chan struct{}
}

func (s heldInterruptStream) Interrupt(context.Context, context.Context, string, string) (agentstream.Frame, error) {
	close(s.entered)
	defer close(s.returned)
	<-s.release
	return nil, agentstream.ErrNoAnswer
}

// The test holds, through public routes alone: a keyed write whose body arrives once the HTTP
// drain bound has passed, which only the one stop of admission ends, since once admitted it
// waits on the issue's lock the test holds; a keyed write admitted before shutdown and held on
// that lock, which commits through the pool once admission has stopped; and an agent interrupt
// held in the agent stream, which net/http no longer tracks once its route has answered.
//
//nolint:paralleltest // it swaps the process-wide default logger (logtest.SetDefault) to read the line shutdown writes at its HTTP drain bound.
func TestShutdownStopsAdmissionAtTheDrainBoundAndClosesThePoolOnceTheJoinReturns(t *testing.T) {
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
	source := heldInterruptStream{Source: agentstream.NewMemory(), entered: make(chan struct{}), release: make(chan struct{}), returned: make(chan struct{})}
	releaseInterrupt := sync.OnceFunc(func() { close(source.release) })
	t.Cleanup(releaseInterrupt)
	router := newInterruptRouter(t, source)
	database := router.database
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('JOIN', 'Join', 'alice')`); err != nil {
		t.Fatalf("create the project: %v", err)
	}
	created := httptest.NewRecorder()
	router.handler.ServeHTTP(created, joinRequest(http.MethodPost, "/api/v1/issues", `{"project":"JOIN","title":"Held at shutdown"}`, ""))
	var issue struct {
		Key string `json:"key"`
	}
	if created.Code != http.StatusCreated || json.Unmarshal(created.Body.Bytes(), &issue) != nil || issue.Key == "" {
		t.Fatalf("create the issue: %d %s", created.Code, created.Body.String())
	}

	interrupted := make(chan int, 1)
	go func() {
		reply := httptest.NewRecorder()
		router.handler.ServeHTTP(reply, joinRequest(http.MethodPost, "/api/v2/agents/"+interruptExitSession+"/interrupts", `{"turn_id":"held"}`, ""))
		interrupted <- reply.Code
	}()
	testwait.Receive(t, "the interrupt's transport call to reach the held agent stream", source.entered)
	if code := testwait.Receive(t, "the interrupt route's answer at its stop wait", interrupted); code != http.StatusConflict {
		t.Fatalf("the held interrupt's route answered %d, want 409 AGENT_NO_ANSWER", code)
	}

	server := httptest.NewServer(router.handler)
	t.Cleanup(server.Close)

	holder := lockIssue(t, database, issue.Key)
	type answer struct {
		status int
		body   string
		err    error
	}
	admitted := make(chan answer, 1)
	go func() {
		request := joinRequest(http.MethodPatch, server.URL+"/api/v1/issues/"+issue.Key, `{"title":"Renamed once admission stopped"}`, "join-admitted")
		response, err := server.Client().Do(request)
		if err != nil {
			admitted <- answer{err: err}
			return
		}
		defer func() { _ = response.Body.Close() }()
		body, err := io.ReadAll(response.Body)
		admitted <- answer{response.StatusCode, string(body), err}
	}()
	storetest.WaitForLockWaiters(t, holder, 1)

	late, err := net.Dial("tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatalf("connect for the write whose body arrives late: %v", err)
	}
	t.Cleanup(func() { _ = late.Close() })
	lateBody := `{"title":"Sent once the drain bound passed"}`
	if _, err := fmt.Fprintf(late, "PATCH /api/v1/issues/%s HTTP/1.1\r\nHost: 127.0.0.1\r\nContent-Type: application/json\r\nX-Dispatch-User: %s\r\nIdempotency-Key: join-late\r\nExpect: 100-continue\r\nContent-Length: %d\r\n\r\n",
		issue.Key, dispatchTestLogin, len(lateBody)); err != nil {
		t.Fatalf("send the late write's header: %v", err)
	}
	lateAnswers := bufio.NewReader(late)
	if err := testwait.Receive(t, "the late write's handler to begin reading its body (its 100 Continue)", continuedOn(lateAnswers)); err != nil {
		t.Fatalf("the late write's interim answer: %v", err)
	}

	router.stop()
	exitDeadline := time.Now().Add(stopGrace - shutdownExitReserve)
	router.background.ArmExit(exitDeadline)
	done := make(chan struct{})
	var returnedAt time.Time
	go func() {
		defer close(done)
		shutdown(shutdownPlan{
			progress: stopProgressOn(t, clock.Real()),
			server:   server.Config, documents: router.documents, pool: database.Pool,
			background: []stopStep{{"api", router.background.Wait}}, stopAdmission: router.background.Stop,
			running: router.background.Running, deregister: func() {}, httpDrain: quickHTTPDrain, probes: shutdownProbes(0),
		}, exitDeadline)
		returnedAt = time.Now()
	}()
	t.Cleanup(func() {
		releaseInterrupt()
		_ = holder.Rollback(ctx)
		_ = late.Close()
		testwait.Receive(t, "shutdown to return at the test's end", done)
	})
	testwait.Until(t, "shutdown's line that its HTTP drain bound passed with requests in flight", func() (string, bool) {
		return "", strings.Contains(logged.String(), `msg="dispatch: settle documents with requests still in flight"`)
	})

	if _, err := late.Write([]byte(lateBody)); err != nil {
		t.Fatalf("send the late write's body: %v", err)
	}
	if err := late.SetReadDeadline(time.Now().Add(promptShutdown)); err != nil {
		t.Fatal(err)
	}
	refused, err := http.ReadResponse(lateAnswers, nil)
	if err != nil {
		t.Fatalf("the write whose body arrived once the drain bound passed had no answer within %v (%v): with admission still open it waits on "+
			"the issue's lock and holds HTTP's drain, and shutdown with it", promptShutdown, err)
	}
	refusal, _ := io.ReadAll(refused.Body)
	_ = refused.Body.Close()
	if refused.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(refusal), "SHUTTING_DOWN") {
		t.Fatalf("the write whose body arrived once the drain bound passed answered %d %s, want 503 SHUTTING_DOWN", refused.StatusCode, refusal)
	}

	if _, err := database.Pool.Exec(ctx, "select 1"); err != nil {
		t.Fatalf("the pool closed while the join still had the admitted write and the interrupt to wait for: %v", err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the issue's lock: %v", err)
	}
	if got := testwait.Receive(t, "the admitted write's answer once the issue's lock was released", admitted); got.err != nil || got.status != http.StatusOK {
		t.Fatalf("the write admitted before shutdown answered %d %s (%v) once admission had stopped, want 200: the pool closed under it", got.status, got.body, got.err)
	}
	var title string
	if err := database.Pool.QueryRow(ctx, `select title from issues where key = $1`, issue.Key).Scan(&title); err != nil || title != "Renamed once admission stopped" {
		t.Fatalf("the issue's title is %q (%v), want the admitted write's, committed through the pool once admission had stopped", title, err)
	}
	testwait.Quiet(t, "shutdown's return", done, joinHeldAfterTheWrite,
		"the interrupt is held in the agent stream until the test releases it, and no state shows whether shutdown gave up on it; releasing it is the only later action")
	if _, err := database.Pool.Exec(ctx, "select 1"); err != nil {
		t.Fatalf("the pool closed while the held interrupt still ran: %v", err)
	}

	releaseInterrupt()
	testwait.Receive(t, "shutdown to return once the interrupt ended", done)
	select {
	case <-source.returned:
	default:
		t.Fatal("shutdown returned before the held interrupt ended")
	}
	if !returnedAt.Before(exitDeadline) {
		t.Fatalf("shutdown returned at %v, at or past the exit deadline %v; want once the join returned", returnedAt, exitDeadline)
	}
	if _, err := database.Pool.Exec(ctx, "select 1"); err == nil {
		t.Fatal("shutdown left the pool open")
	}
	t.Logf("shutdown returned %v before the exit deadline", exitDeadline.Sub(returnedAt).Round(time.Millisecond))
}

func joinRequest(method, target, body, key string) *http.Request {
	request, _ := http.NewRequest(method, target, strings.NewReader(body))
	if strings.HasPrefix(target, "/") {
		request = httptest.NewRequest(method, target, strings.NewReader(body))
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", dispatchTestLogin)
	if key != "" {
		request.Header.Set("Idempotency-Key", key)
	}
	return request
}

func continuedOn(answers *bufio.Reader) <-chan error {
	continued := make(chan error, 1)
	go func() {
		interim, err := http.ReadResponse(answers, nil)
		if err == nil && interim.StatusCode != http.StatusContinue {
			err = fmt.Errorf("the server answered %s before the body, want 100 Continue", interim.Status)
		}
		continued <- err
	}()
	return continued
}

func shutdownStateOf(t *testing.T, router interruptRouter) *startupState {
	t.Helper()
	none := func() {}
	state := &startupState{
		server: &http.Server{Handler: router.handler}, documentService: router.documents, database: router.database,
		background: router.background, appCtx: router.appCtx, runner: jobRunner{roles: roles.All},
		waitFill: none, waitKeepWarm: none, waitCancel: none, waitMergeReads: none, waitMergeBot: none, waitPush: none, stopCount: none,
		stopping: stopProgress{clock: clock.Real()},
	}
	t.Cleanup(state.stopping.end)
	return state
}

func TestThePlannedShutdownKeepsThePoolsOpenWhileTheAPIsJoinIsHeld(t *testing.T) {
	t.Parallel()
	router := newInterruptRouter(t, agentstream.NewMemory())
	database := router.database
	state := shutdownStateOf(t, router)
	joining, release := make(chan struct{}), make(chan struct{})
	releaseJoin := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseJoin)
	var stopped atomic.Bool
	state.background.Stop = func() {
		router.background.Stop()
		stopped.Store(true)
	}
	var joined, countStopped atomic.Bool
	state.background.Wait = func() {
		if !stopped.Load() {
			t.Error("shutdown waits for the API's work with its admission still open")
		}
		close(joining)
		<-release
		router.background.Wait()
		joined.Store(true)
	}
	state.stopCount = func() {
		if !joined.Load() {
			t.Error("shutdown stopped the count of committed events while the API's work could still commit one")
		}
		if _, err := database.Pool.Exec(context.Background(), "select 1"); err != nil {
			t.Errorf("the pool closed before the count of committed events stopped: %v", err)
		}
		countStopped.Store(true)
	}

	router.stop()
	exitDeadline := time.Now().Add(stopGrace - shutdownExitReserve)
	router.background.ArmExit(exitDeadline)
	done := make(chan struct{})
	go func() {
		defer close(done)
		shutdown(state.planShutdown(new(sync.WaitGroup), func() {}).withTimingDefaults(), exitDeadline)
	}()
	t.Cleanup(func() {
		releaseJoin()
		testwait.Receive(t, "shutdown to return at the test's end", done)
	})
	select {
	case <-joining:
	case <-done:
		t.Fatal("shutdown returned without waiting for the API's work")
	case <-testwait.Context(t).Done():
		t.Fatal("shutdown never called the API's Wait")
	}
	if _, err := database.Pool.Exec(context.Background(), "select 1"); err != nil {
		t.Fatalf("the pool closed while the API's Wait was held: %v", err)
	}

	releaseJoin()
	testwait.Receive(t, "shutdown to return once the API's Wait returned", done)
	if _, err := database.Pool.Exec(context.Background(), "select 1"); err == nil {
		t.Fatal("shutdown left the pool open after the API's Wait returned")
	}
	if !countStopped.Load() {
		t.Error("shutdown closed the pool and never stopped the count of committed events")
	}
}
