package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
	return interruptRouter{handler: handler, background: background, documents: documentService, database: database, stop: stop}
}

func TestAnAgentInterruptStillReadingItsBodyWhileHTTPDrainsReachesItsTransport(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	stream.SetInterrupt(interruptExitSession, agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`))
	router := newInterruptRouter(t, stream)
	active := make(chan struct{})
	var once sync.Once
	server := httptest.NewUnstartedServer(router.handler)
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateActive {
			once.Do(func() { close(active) })
		}
	}
	server.Start()
	t.Cleanup(server.Close)

	conn, err := net.Dial("tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatalf("connect to the server: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	body := `{"turn_id":"held"}`
	if _, err := fmt.Fprintf(conn, "POST /api/v2/agents/%s/interrupts HTTP/1.1\r\nHost: 127.0.0.1\r\nContent-Type: application/json\r\nX-Dispatch-User: alice\r\nContent-Length: %d\r\n\r\n",
		interruptExitSession, len(body)); err != nil {
		t.Fatalf("send the interrupt's header: %v", err)
	}
	testwait.Receive(t, "the server to read the interrupt's header", active)

	router.stop()
	router.background.ArmExit(time.Now().Add(stopGrace - shutdownExitReserve))
	done := make(chan struct{})
	go func() {
		defer close(done)
		shutdown(clock.Real(), shutdownPlan{
			server: server.Config, documents: router.documents, pool: router.database.Pool,
			background: []shutdownStep{{"api", router.background.Wait}}, stopAdmission: router.background.Stop,
			running: router.background.Running, deregister: func() {}, httpDrain: httpDrainBeforeDocuments, probes: shutdownProbes(0),
		}, time.Time{})
	}()
	testwait.Until(t, "HTTP's drain to close the listener with the interrupt's request still in flight", func() (error, bool) {
		probe, err := net.Dial("tcp", server.Listener.Addr().String())
		if err == nil {
			_ = probe.Close()
		}
		return err, err != nil
	})
	if _, err := conn.Write([]byte(body)); err != nil {
		t.Fatalf("send the interrupt's body: %v", err)
	}
	response, err := http.ReadResponse(bufio.NewReader(conn), nil)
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
