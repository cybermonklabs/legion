package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const agentInterruptExitWarning = "dispatch: stopped waiting for agent-stream interrupts at exit"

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

//nolint:paralleltest // it swaps the process-wide default logger (logtest.SetDefault).
func TestShutdownPassesAHeldAgentInterruptAtTheExitDeadlineThenClosesThePool(t *testing.T) {
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logged, nil))
	database := storetest.Open(t)
	source := heldInterruptStream{Source: agentstream.NewMemory(), entered: make(chan struct{}), release: make(chan struct{}), returned: make(chan struct{})}
	t.Cleanup(sync.OnceFunc(func() { close(source.release) }))
	boot, err := resolveBootConfig(envGetter(headerIdentityEnvironment(map[string]string{"DISPATCH_NATS_DISABLED": "1"})))
	if err != nil {
		t.Fatal(err)
	}
	broker := events.NewBroker()
	documentService := docs.New(docs.Deps{Store: database, Events: broker})
	lifetime, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	const origin = "http://127.0.0.1"
	appCtx, err := appContextFor(t, boot, routes.AppContextOptions{
		ServerURL: origin, Store: database, Docs: documentService, Events: broker, Lifetime: lifetime, AgentStream: source,
	})
	if err != nil {
		t.Fatalf("build the router: %v", err)
	}
	handler, background := routes.New(appCtx, roles.All)
	server := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(server.Close)

	request := httptest.NewRequest(http.MethodPost, origin+"/api/v2/agents/01a2a068-fd3e-7a8e-8ad8-a783afc75a24/interrupts", strings.NewReader(`{"turn_id":"held"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "alice")
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		reply := httptest.NewRecorder()
		handler.ServeHTTP(reply, request)
		answered <- reply
	}()
	testwait.Receive(t, "the interrupt's transport call to reach the held agent stream", source.entered)
	if reply := testwait.Receive(t, "the interrupt route's answer at its stop wait", answered); reply.Code != http.StatusConflict {
		t.Fatalf("the held interrupt answered %d %s, want 409 AGENT_NO_ANSWER", reply.Code, reply.Body.String())
	}

	stop()
	exitDeadline := time.Now().Add(2 * time.Second)
	background.ArmExit(exitDeadline)
	passed := make(chan time.Time, 1)
	openAfterPass := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		shutdown(clock.Real(), server.Config, documentService, database.Pool, func() {
			background.Wait()
			passed <- time.Now()
			_, err := database.Pool.Exec(context.Background(), "select 1")
			openAfterPass <- err
		}, func() {}, background.CloseAfterDrain, background.Running, func() {}, nil, httpDrainBeforeDocuments, exitDeadline, shutdownProbes(0))
	}()

	testwait.Quiet(t, "the background wait's pass of the held interrupt", passed, time.Until(exitDeadline)-250*time.Millisecond,
		"the exit deadline is on the real clock (natsExitWait.arm uses time.AfterFunc), and the real Postgres pool keeps this test out of a synctest bubble, so no state shows an early pass")
	if _, err := database.Pool.Exec(context.Background(), "select 1"); err != nil {
		t.Fatalf("the pool closed before the exit deadline with the interrupt held: %v", err)
	}

	passedAt := testwait.Receive(t, "the background wait to pass the held interrupt at the exit deadline", passed)
	if late := passedAt.Sub(exitDeadline); late < 0 || late > time.Second {
		t.Fatalf("the background wait passed the held interrupt %s after the exit deadline, want between 0 and 1s", late)
	}
	line := logged.Lines(agentInterruptExitWarning)
	var warning struct {
		Time       time.Time `json:"time"`
		Level      string    `json:"level"`
		Interrupts int       `json:"interrupts"`
	}
	if strings.Count(line, agentInterruptExitWarning) != 1 || json.Unmarshal([]byte(line), &warning) != nil ||
		warning.Level != "WARN" || warning.Interrupts != 1 {
		t.Fatalf("shutdown logged %q, want one WARN naming one agent-stream interrupt:\n%s", line, logged.String())
	}
	if warning.Time.Before(exitDeadline) || warning.Time.After(passedAt) {
		t.Fatalf("the interrupt warning was logged at %s, want at or after the exit deadline %s and before the pass at %s", warning.Time, exitDeadline, passedAt)
	}
	if err := testwait.Receive(t, "the pool read right after the pass", openAfterPass); err != nil {
		t.Fatalf("the pool was closed before the background wait passed the interrupt: %v", err)
	}

	testwait.Receive(t, "shutdown to return once it closed the pool", done)
	if _, err := database.Pool.Exec(context.Background(), "select 1"); err == nil {
		t.Fatal("shutdown left the pool open after it passed the held interrupt")
	}
	select {
	case <-source.returned:
		t.Fatal("the interrupt returned before the pool closed, so the test did not hold it past the exit deadline")
	default:
	}
}
