//go:build testhooks

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/agentstream"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/app"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/roles"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const agentStreamExitWarning = "dispatch: stopped waiting for agent-stream work at the exit deadline"

const interruptExitSession = "01a2a068-fd3e-7a8e-8ad8-a783afc75a24"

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

//nolint:paralleltest // it swaps the process-wide default logger (logtest.SetDefault).
func TestShutdownPassesAHeldAgentInterruptAtTheExitDeadlineThenClosesThePool(t *testing.T) {
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logged, nil))
	source := heldInterruptStream{Source: agentstream.NewMemory(), entered: make(chan struct{}), release: make(chan struct{}), returned: make(chan struct{})}
	t.Cleanup(sync.OnceFunc(func() { close(source.release) }))
	router := newInterruptRouter(t, source)
	database := router.database
	server := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(server.Close)

	request := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/v2/agents/"+interruptExitSession+"/interrupts", strings.NewReader(`{"turn_id":"held"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "alice")
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		reply := httptest.NewRecorder()
		router.handler.ServeHTTP(reply, request)
		answered <- reply
	}()
	testwait.Receive(t, "the interrupt's transport call to reach the held agent stream", source.entered)
	if reply := testwait.Receive(t, "the interrupt route's answer at its stop wait", answered); reply.Code != http.StatusConflict {
		t.Fatalf("the held interrupt answered %d %s, want 409 AGENT_NO_ANSWER", reply.Code, reply.Body.String())
	}

	router.stop()
	exitDeadline := time.Now().Add(2 * time.Second)
	router.background.ArmExit(exitDeadline)
	passed := make(chan time.Time, 1)
	openAfterPass := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		shutdown(shutdownPlan{
			progress: stopProgressOn(t, clocktest.New(exitDeadline)),
			server:   server.Config, documents: router.documents, pool: database.Pool,
			background: []stopStep{{"api", func() {
				router.background.Wait()
				passed <- time.Now()
				_, err := database.Pool.Exec(context.Background(), "select 1")
				openAfterPass <- err
			}}},
			stopAdmission: router.background.Stop,
			running:       router.background.Running, deregister: func() {}, httpDrain: httpDrainBeforeDocuments, probes: shutdownProbes(0),
		}, exitDeadline)
	}()

	passedAt := testwait.Receive(t, "the join to pass the held interrupt at the exit deadline", passed)
	if late := passedAt.Sub(exitDeadline); late < 0 || late > time.Second {
		t.Fatalf("the join passed the held interrupt %s after the exit deadline, want between 0 and 1s", late)
	}
	line := logged.Lines(agentStreamExitWarning)
	var warning struct {
		Time       time.Time `json:"time"`
		Level      string    `json:"level"`
		Interrupts int       `json:"interrupts"`
	}
	if strings.Count(line, agentStreamExitWarning) != 1 || json.Unmarshal([]byte(line), &warning) != nil ||
		warning.Level != "WARN" || warning.Interrupts != 1 {
		t.Fatalf("shutdown logged %q, want one WARN naming one agent-stream interrupt:\n%s", line, logged.String())
	}
	if warning.Time.Before(exitDeadline) || warning.Time.After(passedAt) {
		t.Fatalf("the interrupt warning was logged at %s, want at or after the exit deadline %s and before the pass at %s", warning.Time, exitDeadline, passedAt)
	}
	if err := testwait.Receive(t, "the pool read right after the pass", openAfterPass); err != nil {
		t.Fatalf("the pool was closed before the join passed the interrupt: %v", err)
	}

	testwait.Receive(t, "shutdown to return once it closed the pool", done)
	if line := logged.Lines(joinsPastDeadlineWarning); line != "" {
		t.Fatalf("shutdown also warned of the interrupt that the API's join passed: %s", line)
	}
	if _, err := database.Pool.Exec(context.Background(), "select 1"); err == nil {
		t.Fatal("shutdown left the pool open after it passed the held interrupt")
	}
	select {
	case <-source.returned:
		t.Fatal("the interrupt returned before the pool closed, so the test did not hold it past the exit deadline")
	default:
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
