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
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

const agentStreamExitWarning = "dispatch: stopped waiting for agent-stream work at the exit deadline"

const interruptExitSession = "01a2a068-fd3e-7a8e-8ad8-a783afc75a24"

type exitedInterruptStream struct {
	agentstream.Source
	entered  chan struct{}
	returned chan time.Time
	release  chan struct{}
}

func (s exitedInterruptStream) Interrupt(send, reply context.Context, sessionID, turnID string) (agentstream.Frame, error) {
	close(s.entered)
	frame, err := s.Source.Interrupt(send, reply, sessionID, turnID)
	s.returned <- time.Now()
	<-s.release
	return frame, err
}

type interruptRouter struct {
	handler    http.Handler
	background api.Background
	appCtx     *routes.AppContext
	documents  *docs.Service
	database   *store.Store
	stop       context.CancelFunc
}

func newInterruptRouter(t *testing.T, source agentstream.Source) interruptRouter {
	t.Helper()
	database := storetest.Open(t)
	boot, err := resolveBootConfig(envGetter(headerIdentityEnvironment(map[string]string{"DISPATCH_NATS_DISABLED": "1"})))
	if err != nil {
		t.Fatal(err)
	}
	broker := events.NewBroker()
	documentService := docs.New(docs.Deps{Store: database, Events: broker})
	lifetime, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	appCtx, err := appContextFor(t, boot, routes.AppContextOptions{
		ServerURL: "http://127.0.0.1", Store: database, Docs: documentService, Events: broker, Lifetime: lifetime, AgentStream: source,
	})
	if err != nil {
		t.Fatalf("build the router: %v", err)
	}
	handler, background := routes.New(appCtx, app.MountAPI, roles.All)
	return interruptRouter{handler: handler, background: background, appCtx: appCtx, documents: documentService, database: database, stop: stop}
}

//nolint:paralleltest // HoldStalledWrite inspects every goroutine's stack, and the test swaps the default logger.
func TestShutdownJoinsAnAgentInterruptItsTransportExitReleasedBeforeClosingThePool(t *testing.T) {
	testnats.RequireSocketQueues(t)
	_, url := testnats.Start(t)
	hold := testnats.StartHandshakeHold(t, url)
	conn, err := dialAgentStream("dispatch-agent-stream", []string{hold.URL()}, bootEnvironment(nil).lookup, natscred.Credential{},
		envoybustest.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		t.Fatalf("dial Dispatch's agent-stream connection: %v", err)
	}
	t.Cleanup(conn.Close)
	t.Cleanup(hold.Release)
	testwait.Eventually(t, "Dispatch's agent-stream connection to connect", conn.IsConnected)
	transport := agentstream.NewNATS(conn)
	t.Cleanup(transport.Close)
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logged, nil))
	source := exitedInterruptStream{Source: transport, entered: make(chan struct{}), returned: make(chan time.Time, 1), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(source.release) })
	t.Cleanup(release)
	router := newInterruptRouter(t, source)
	database := router.database
	server := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(server.Close)
	thaw := hold.HoldStalledWrite(t, conn)
	defer thaw()
	if t.Failed() {
		return
	}

	request := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/v2/agents/"+interruptExitSession+"/interrupts", strings.NewReader(`{"turn_id":"held"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "alice")
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		reply := httptest.NewRecorder()
		router.handler.ServeHTTP(reply, request)
		answered <- reply
	}()
	testwait.Receive(t, "the interrupt's transport call to reach the agent stream whose writer is stalled", source.entered)
	if reply := testwait.Receive(t, "the interrupt route's answer at its stop wait", answered); reply.Code != http.StatusConflict {
		t.Fatalf("the held interrupt answered %d %s, want 409 AGENT_NO_ANSWER", reply.Code, reply.Body.String())
	}

	router.stop()
	cut := time.Now().Add(2 * time.Second)
	exitDeadline := cut.Add(stopGrace - shutdownExitReserve)
	router.background.ArmExit(exitDeadline)
	transport.ArmExit(cut)
	joined := make(chan time.Time, 1)
	openAfterJoin := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		shutdown(shutdownPlan{
			progress: stopProgressOn(t, clocktest.New(exitDeadline)),
			server:   server.Config, documents: router.documents, pool: database.Pool,
			background: []stopStep{{"api", func() {
				router.background.WaitConsumers()
				joined <- time.Now()
				_, err := database.Pool.Exec(context.Background(), "select 1")
				openAfterJoin <- err
			}}},
			stopAdmission: router.background.Stop,
			running:       router.background.Running, deregister: func() {}, httpDrain: httpDrainBeforeDocuments, probes: shutdownProbes(0),
			continuation: shutdownContinuation{finishBackground: router.background.Wait},
		}, exitDeadline)
	}()

	transportAt := testwait.Receive(t, "the interrupt's transport call to return once the agent stream's exit cut its stalled writer", source.returned)
	if late := transportAt.Sub(cut); late < 0 || late > time.Second {
		t.Fatalf("the interrupt's transport call returned %s after the agent stream's exit, want between 0 and 1s: only that exit releases its stalled writer", late)
	}
	testwait.Quiet(t, "the API join's return while the interrupt its transport returned to still runs", joined, 500*time.Millisecond,
		"the test holds the interrupt's body after its transport returned at the agent stream's exit, and a full join of agent interrupts waits for that body")
	if _, err := database.Pool.Exec(context.Background(), "select 1"); err != nil {
		t.Fatalf("the pool closed with the agent interrupt still running: %v", err)
	}

	released := time.Now()
	release()
	if joinedAt := testwait.Receive(t, "the API join to return once the agent interrupt returned", joined); joinedAt.Before(released) {
		t.Fatalf("the API join returned at %s, before the agent interrupt it joins was released at %s", joinedAt, released)
	}
	if !conn.IsClosed() {
		t.Fatalf("the joined agent-stream transport is %v, want CLOSED", conn.Status())
	}
	if err := testwait.Receive(t, "the pool read right after the join", openAfterJoin); err != nil {
		t.Fatalf("the pool was closed before the API joined the interrupt: %v", err)
	}
	testwait.Receive(t, "shutdown to return once it closed the pool", done)
	if line := logged.Lines(joinsPastDeadlineWarning); line != "" {
		t.Fatalf("shutdown also warned of the interrupt that the API's join passed: %s", line)
	}
	if _, err := database.Pool.Exec(context.Background(), "select 1"); err == nil {
		t.Fatal("shutdown left the pool open after it joined the agent interrupt")
	}
	for _, warning := range []string{agentStreamExitWarning, stillJoiningWarning, joinsPastDeadlineWarning} {
		if line := logged.Lines(warning); line != "" {
			t.Fatalf("shutdown logged %q for an agent interrupt it joins whole:\n%s", line, logged.String())
		}
	}
}

func TestAnAgentInterruptStillReadingItsBodyWhileHTTPDrainsReachesItsTransport(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	stream.SetInterrupt(interruptExitSession, agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`))
	router := newInterruptRouter(t, stream)
	server := httptest.NewServer(router.handler)
	t.Cleanup(server.Close)

	conn, err := net.Dial("tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatalf("connect to the server: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	body := `{"turn_id":"held"}`
	if _, err := fmt.Fprintf(conn, "POST /api/v2/agents/%s/interrupts HTTP/1.1\r\nHost: 127.0.0.1\r\nContent-Type: application/json\r\nX-Dispatch-User: alice\r\nExpect: 100-continue\r\nContent-Length: %d\r\n\r\n",
		interruptExitSession, len(body)); err != nil {
		t.Fatalf("send the interrupt's header: %v", err)
	}
	answers := bufio.NewReader(conn)
	if err := testwait.Receive(t, "the interrupt's handler to begin reading its body (its 100 Continue)", continuedOn(answers)); err != nil {
		t.Fatalf("the interrupt's interim answer: %v", err)
	}

	router.stop()
	router.background.ArmExit(time.Now().Add(stopGrace - shutdownExitReserve))
	done := make(chan struct{})
	go func() {
		defer close(done)
		shutdown(shutdownPlan{
			progress: stopProgressOn(t, clock.Real()),
			server:   server.Config, documents: router.documents, pool: router.database.Pool,
			background: []stopStep{{"api", router.background.Wait}}, stopAdmission: router.background.Stop,
			running: router.background.Running, deregister: func() {}, httpDrain: httpDrainBeforeDocuments, probes: shutdownProbes(0),
		}, time.Now().Add(stopGrace-shutdownExitReserve))
	}()
	_ = testwait.Until(t, "HTTP's drain to close the listener with the interrupt's request still in flight", func() (error, bool) {
		probe, err := net.Dial("tcp", server.Listener.Addr().String())
		if err == nil {
			_ = probe.Close()
		}
		return err, err != nil
	})
	if _, err := conn.Write([]byte(body)); err != nil {
		t.Fatalf("send the interrupt's body: %v", err)
	}
	response, err := http.ReadResponse(answers, nil)
	if err != nil {
		t.Fatalf("read the interrupt's answer: %v", err)
	}
	defer func() { _ = response.Body.Close() }()
	var answer struct {
		Outcome string `json:"outcome"`
		Code    string `json:"code"`
	}
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
		t.Fatalf("decode the interrupt's answer: %v", err)
	}
	if response.StatusCode != http.StatusOK || answer.Outcome != "nothing_to_stop" {
		t.Fatalf("the interrupt that read its body while HTTP drained answered %d %+v, want 200 nothing_to_stop from its transport", response.StatusCode, answer)
	}
	if seen := stream.Interrupts(interruptExitSession); !slices.Equal(seen, []string{"held"}) {
		t.Fatalf("the agent stream saw the stop requests %q, want the held interrupt's turn", seen)
	}
	testwait.Receive(t, "shutdown to return once the interrupt was answered", done)
}
