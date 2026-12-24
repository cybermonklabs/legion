package api

import (
	"context"
	"fmt"
	"net"
	"sync"
	"testing"

	gws "github.com/gorilla/websocket"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestSocketsOpeningAsDispatchShutsDownCloseWithServiceRestart(t *testing.T) {
	t.Parallel()
	held := clocktest.Held()
	rig := newLiveSocketRig(t, testServerOptions{clock: held, liveSocketClock: held}, nil)

	const pages = 16
	serving := make([]*socketClient, pages)
	for i := range serving {
		serving[i] = rig.dialBuild(t, "dev", asUser("alice"))
	}
	rig.sockets(t, pages)

	type pageRun struct {
		opened   int
		failures []error
		last     *gws.Conn
	}
	start, waited := make(chan struct{}), make(chan struct{})
	waitReturned := sync.OnceFunc(func() { close(waited) })
	defer waitReturned()
	pagesCtx, cancelPages := context.WithCancel(context.Background())
	var workers sync.WaitGroup
	testcleanup.Add(t, func() {
		cancelPages()
		testwait.Returns(t, "every page's dialing goroutine to return once the pages were cancelled", workers.Wait)
	})
	dialed := make(chan struct{}, pages)
	runs := make(chan pageRun, pages)
	for range pages {
		workers.Go(func() {
			var run pageRun
			defer func() { runs <- run }()
			select {
			case <-start:
			case <-pagesCtx.Done():
				return
			}
			for last := false; !last && pagesCtx.Err() == nil; {
				select {
				case <-waited:
					last = true
				default:
				}
				conn, release, err := dialLiveSocketAsAlice(pagesCtx, liveSocketOfBuild(rig, "dev"))
				run.opened++
				if run.opened == 1 {
					dialed <- struct{}{}
				}
				if err != nil {
					run.failures = append(run.failures, err)
					continue
				}
				if last {
					conn.SetCloseHandler(func(int, string) error { return nil })
					run.last = conn
				}
				if err := endsWithServiceRestart(conn); err != nil {
					run.failures = append(run.failures, err)
				}
				if !last {
					release()
				}
			}
		})
	}

	returned := make(chan struct{})
	go func() {
		rig.served.liveSockets.wait()
		close(returned)
	}()
	close(start)
	for range pages {
		testwait.Receive(t, "each page's first dial beside the shutdown's wait", dialed)
	}
	rig.stop()
	testwait.Receive(t, "the shutdown's wait for the sockets to return after the signal", returned)
	waitReturned()

	opened, last := 0, make([]*gws.Conn, 0, pages)
	for range pages {
		run := testwait.Receive(t, "each page's dials to end, every socket it opened ended by Dispatch", runs)
		opened += run.opened
		if run.last != nil {
			last = append(last, run.last)
		}
		for _, err := range run.failures {
			t.Error(err)
		}
	}
	t.Logf("%d sockets served at the signal; %d opened while Dispatch shut down, %d of them after its wait returned", pages, opened, len(last))
	if len(last) != pages {
		t.Fatalf("%d pages opened a socket after the wait returned, want every one (%d)", len(last), pages)
	}
	if open := rig.served.liveSockets.all(); len(open) != 0 {
		t.Fatalf("%d sockets in the server's set after its wait returned", len(open))
	}
	for i, client := range serving {
		if code, _ := client.closeCode(t); code != gws.CloseServiceRestart {
			t.Errorf("socket %d, open at the signal, closed with %d, want 1012", i, code)
		}
	}
}

func dialLiveSocketAsAlice(ctx context.Context, url string) (*gws.Conn, func(), error) {
	dialer := *gws.DefaultDialer
	dialer.HandshakeTimeout = 0
	stop := func() bool { return false }
	dialer.NetDialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
		if err != nil {
			return nil, err
		}
		stop = context.AfterFunc(ctx, func() { _ = conn.Close() })
		return conn, nil
	}
	conn, response, err := dialer.DialContext(ctx, url, asUser("alice"))
	if err != nil {
		stop()
		status := "no response"
		if response != nil {
			status = response.Status
		}
		return nil, nil, fmt.Errorf("open %s: %v (%s)", url, err, status)
	}
	return conn, func() {
		stop()
		_ = conn.Close()
	}, nil
}

func endsWithServiceRestart(conn *gws.Conn) error {
	for {
		if _, _, err := conn.ReadMessage(); err != nil {
			if gws.IsCloseError(err, gws.CloseServiceRestart) {
				return nil
			}
			return fmt.Errorf("a socket opened as Dispatch shut down ended with %v, want 1012", err)
		}
	}
}

<<<<<<< ours
||||||| base
const agentSubscriptionExitWarning = "dispatch: stopped waiting for agent-stream subscriptions at exit"

//nolint:paralleltest // it swaps the process-wide default logger (captureLog, logtest.SetDefault).
func TestDispatchAgentSubscriptionsStopWaitingAtExitDeadline(t *testing.T) {
	testnats.RequireSocketQueues(t)
	_, url := testnats.Start(t)
	hold := testnats.StartHandshakeHold(t, url)
	conn := dialShutdownAgentStream(t, hold.URL())
	rig := newLiveSocketRig(t, testServerOptions{agentStream: agentstream.NewNATS(conn)}, nil)
	clients := []*socketClient{rig.dialBuild(t, "dev", asUser("alice")), rig.dialBuild(t, "dev", asUser("alice"))}
	for _, client := range clients {
		client.subscribeAgent(t, "agent", plannerSessionID)
		client.agentFrame(t, "agent", agentEventResponder)
	}
	hold.HoldStalledWrite(t, conn)
	if t.Failed() {
		return
	}

	logged := captureLog(t)
	rig.stop()
	deadline := time.Now().Add(time.Second)
	var continued time.Time
	testnats.AnswersWithin(t, 10*time.Second, "shutdown to continue past the live sockets with the NATS write still held", func() error {
		rig.served.natsExit.arm(deadline)
		rig.served.waitBackground()
		continued = time.Now()
		return nil
	})
	testnats.RequireLockHeld(t, conn)
	if late := continued.Sub(deadline); late < 0 || late > time.Second {
		t.Errorf("shutdown continued %s after the exit deadline, want between 0 and 1s", late)
	}
	if open := rig.served.liveSockets.all(); len(open) != 0 {
		t.Errorf("shutdown continued with %d live socket handlers still running", len(open))
	}
	for _, client := range clients {
		if code, _ := client.closeCode(t); code != gws.CloseServiceRestart {
			t.Errorf("live socket closed with %d, want service restart (1012)", code)
		}
	}
	warning := logged.Lines(agentSubscriptionExitWarning)
	if strings.Count(warning, agentSubscriptionExitWarning) != 1 ||
		!strings.Contains(warning, "level=WARN") || !strings.Contains(warning, "subscriptions=2") {
		t.Fatalf("shutdown logged %q, want one warning counting two agent subscriptions", logged.String())
	}
	t.Logf("shutdown continued %s after the exit deadline with the NATS write still held: %s", continued.Sub(deadline).Round(time.Millisecond), strings.TrimSpace(warning))
}

func TestDispatchHealthyAgentSubscriptionsFinishBeforeShutdownContinues(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	conn := dialShutdownAgentStream(t, url)
	release, finish := heldUntilReleased(t)
	defer finish()
	source := heldAgentUnsubscribe{
		Source: agentstream.NewNATS(conn), release: release,
		entered: make(chan struct{}), ended: make(chan struct{}),
	}
	logged, logger := serverLog()
	rig := newLiveSocketRig(t, testServerOptions{agentStream: source, logger: logger}, nil)
	client := rig.dialBuild(t, "dev", asUser("alice"))
	client.subscribeAgent(t, "agent", plannerSessionID)
	client.agentFrame(t, "agent", agentEventResponder)

	rig.stop()
	ids, continued := make(chan uint64, 1), make(chan bool, 1)
	go func() {
		ids <- goroutinetest.ID()
		rig.served.natsExit.arm(time.Now().Add(pastTheRun))
		rig.served.waitBackground()
		select {
		case <-source.ended:
			continued <- true
		default:
			continued <- false
		}
	}()
	if code, _ := client.closeCode(t); code != gws.CloseServiceRestart {
		t.Fatalf("live socket closed with %d, want service restart (1012)", code)
	}
	testwait.Receive(t, "the real NATS unsubscribe to reach its completion gate", source.entered)
	id := testwait.Receive(t, "the shutdown wait's goroutine to start", ids)
	awaitParked(t, "shutdown", id, workWaitState, "(*liveSocketSet).wait", func() string {
		select {
		case <-continued:
			return "shutdown continued without joining the live socket while its agent subscription was ending"
		default:
			return ""
		}
	})
	finish()
	if !testwait.Receive(t, "shutdown to continue after the agent subscription ends", continued) {
		t.Fatal("shutdown continued before the agent subscription returned")
	}
	if open := rig.served.liveSockets.all(); len(open) != 0 {
		t.Errorf("shutdown continued with %d live socket handlers still running", len(open))
	}
	if warning := logged.Lines(agentSubscriptionExitWarning); warning != "" {
		t.Fatalf("healthy shutdown logged an agent subscription timeout: %s", warning)
	}
}

type heldAgentUnsubscribe struct {
	agentstream.Source
	release <-chan struct{}
	entered chan struct{}
	ended   chan struct{}
}

func (s heldAgentUnsubscribe) Subscribe(sessionID string, deliver func(agentstream.Frame)) (func(), error) {
	stop, err := s.Source.Subscribe(sessionID, deliver)
	if err != nil {
		return nil, err
	}
	return func() {
		stop()
		close(s.entered)
		<-s.release
		close(s.ended)
	}, nil
}

=======
const agentSubscriptionExitWarning = "dispatch: stopped waiting for agent-stream subscriptions at exit"

// If this test fails because it is brittle, delete it.
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it swaps the process-wide default logger (captureLog, logtest.SetDefault).
func TestDispatchAgentSubscriptionsStopWaitingAtExitDeadline(t *testing.T) {
	testnats.RequireSocketQueues(t)
	_, url := testnats.Start(t)
	hold := testnats.StartHandshakeHold(t, url)
	conn := dialShutdownAgentStream(t, hold.URL())
	rig := newLiveSocketRig(t, testServerOptions{agentStream: agentstream.NewNATS(conn)}, nil)
	clients := []*socketClient{rig.dialBuild(t, "dev", asUser("alice")), rig.dialBuild(t, "dev", asUser("alice"))}
	for _, client := range clients {
		client.subscribeAgent(t, "agent", plannerSessionID)
		client.agentFrame(t, "agent", agentEventResponder)
	}
	hold.HoldStalledWrite(t, conn)
	if t.Failed() {
		return
	}

	logged := captureLog(t)
	rig.stop()
	deadline := time.Now().Add(time.Second)
	var continued time.Time
	testnats.AnswersWithin(t, 10*time.Second, "shutdown to continue past the live sockets with the NATS write still held", func() error {
		rig.served.natsExit.arm(deadline)
		rig.served.waitBackground()
		continued = time.Now()
		return nil
	})
	testnats.RequireLockHeld(t, conn)
	if late := continued.Sub(deadline); late < 0 || late > time.Second {
		t.Errorf("shutdown continued %s after the exit deadline, want between 0 and 1s", late)
	}
	if open := rig.served.liveSockets.all(); len(open) != 0 {
		t.Errorf("shutdown continued with %d live socket handlers still running", len(open))
	}
	for _, client := range clients {
		if code, _ := client.closeCode(t); code != gws.CloseServiceRestart {
			t.Errorf("live socket closed with %d, want service restart (1012)", code)
		}
	}
	warning := logged.Lines(agentSubscriptionExitWarning)
	if strings.Count(warning, agentSubscriptionExitWarning) != 1 ||
		!strings.Contains(warning, "level=WARN") || !strings.Contains(warning, "subscriptions=2") {
		t.Fatalf("shutdown logged %q, want one warning counting two agent subscriptions", logged.String())
	}
	t.Logf("shutdown continued %s after the exit deadline with the NATS write still held: %s", continued.Sub(deadline).Round(time.Millisecond), strings.TrimSpace(warning))
}

func TestDispatchHealthyAgentSubscriptionsFinishBeforeShutdownContinues(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	conn := dialShutdownAgentStream(t, url)
	release, finish := heldUntilReleased(t)
	defer finish()
	source := heldAgentUnsubscribe{
		Source: agentstream.NewNATS(conn), release: release,
		entered: make(chan struct{}), ended: make(chan struct{}),
	}
	logged, logger := serverLog()
	rig := newLiveSocketRig(t, testServerOptions{agentStream: source, logger: logger}, nil)
	client := rig.dialBuild(t, "dev", asUser("alice"))
	client.subscribeAgent(t, "agent", plannerSessionID)
	client.agentFrame(t, "agent", agentEventResponder)

	rig.stop()
	ids, continued := make(chan uint64, 1), make(chan bool, 1)
	go func() {
		ids <- goroutinetest.ID()
		rig.served.natsExit.arm(time.Now().Add(pastTheRun))
		rig.served.waitBackground()
		select {
		case <-source.ended:
			continued <- true
		default:
			continued <- false
		}
	}()
	if code, _ := client.closeCode(t); code != gws.CloseServiceRestart {
		t.Fatalf("live socket closed with %d, want service restart (1012)", code)
	}
	testwait.Receive(t, "the real NATS unsubscribe to reach its completion gate", source.entered)
	id := testwait.Receive(t, "the shutdown wait's goroutine to start", ids)
	awaitParked(t, "shutdown", id, workWaitState, "(*liveSocketSet).wait", func() string {
		select {
		case <-continued:
			return "shutdown continued without joining the live socket while its agent subscription was ending"
		default:
			return ""
		}
	})
	finish()
	if !testwait.Receive(t, "shutdown to continue after the agent subscription ends", continued) {
		t.Fatal("shutdown continued before the agent subscription returned")
	}
	if open := rig.served.liveSockets.all(); len(open) != 0 {
		t.Errorf("shutdown continued with %d live socket handlers still running", len(open))
	}
	if warning := logged.Lines(agentSubscriptionExitWarning); warning != "" {
		t.Fatalf("healthy shutdown logged an agent subscription timeout: %s", warning)
	}
}

type heldAgentUnsubscribe struct {
	agentstream.Source
	release <-chan struct{}
	entered chan struct{}
	ended   chan struct{}
}

func (s heldAgentUnsubscribe) Subscribe(sessionID string, deliver func(agentstream.Frame)) (func(), error) {
	stop, err := s.Source.Subscribe(sessionID, deliver)
	if err != nil {
		return nil, err
	}
	return func() {
		stop()
		close(s.entered)
		<-s.release
		close(s.ended)
	}, nil
}

>>>>>>> theirs
func dialShutdownAgentStream(t *testing.T, url string) *natsgo.Conn {
	t.Helper()
	emptyEnv := func(string) (string, bool) { return "", false }
	conn, err := bus.Dial("dispatch-agent-stream", []string{url}, emptyEnv, bus.WithConnectInBackground(), bus.WithSilentCutDetection())
	if err != nil {
		t.Fatalf("dial Dispatch's agent-stream connection: %v", err)
	}
	testcleanup.Add(t, conn.Close)
	testwait.Eventually(t, "Dispatch's agent-stream connection to connect", conn.IsConnected)
	return conn
}
