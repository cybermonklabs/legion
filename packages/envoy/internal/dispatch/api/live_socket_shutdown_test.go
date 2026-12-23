package api

import (
	"context"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestSocketsOpeningAsDispatchShutsDownCloseWithServiceRestart: http.Server.Shutdown counts no
// hijacked connection, so a page's GET /ws/live upgrade can complete while Dispatch shuts down -
// after the shutdown's wait for every socket (waitBackground) has begun, and even after it has
// returned. Each such socket closes with 1012, as a restart closes an open one, and none joins the
// sockets that wait counts once it has begun: wait stops their count (duty.Work) under the set's
// lock, so the set refuses every socket from then on, and a socket counted after the wait returned
// would serve on while the database pool closes.
//
// The wait begins with sockets already serving, as a deploy's does. The racing dials do not
// order their handlers' count before that wait, so only the set's own lock can: add counts a
// socket and puts it in the set under that lock, and wait stops the count under it, so each
// socket is either counted and in the set, where the shutdown closes it, or refused. Pages open
// sockets throughout shutdown, and each opens one more after the wait returns, which it keeps
// open without answering its close: a server that counted that socket would hold it in its set
// for liveSocketCloseWait more, waiting for the answer. That wait runs on the sockets'
// read-deadline clock, a fake no one moves here (liveSocketClock), so such a socket stays in the
// set until its page lets it go, and the set read before then finds it there however late the
// read comes.
//
// The pages dial and read on goroutines of their own, under a context the test's cleanup cancels:
// that closes every connection a page opened, the one a dial still waits on and the ones it has
// collected, and the cleanup returns once every page has, so a test that fails while a page waits
// leaves none behind.
func TestSocketsOpeningAsDispatchShutsDownCloseWithServiceRestart(t *testing.T) {
	t.Parallel()
	// This test drives shutdown, not credential rechecks, age rotation, or read deadlines.
	// A slow credential recheck can rotate a socket with 4001 before the shutdown signal.
	// Hold the clocks that drive these timers; the test controls when shutdown starts.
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
		// last is the socket the page opened once the wait had returned, still open.
		last *gws.Conn
	}
	start, waited := make(chan struct{}), make(chan struct{})
	// waitReturned tells the pages the wait has returned; a test that fails first tells them too, so
	// none dials on past its end.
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
	// Every page has opened a socket beside the wait before the signal closes the ones it serves.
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
	// Every socket the wait counted had ended when it returned, and it counted none of those opened
	// after, which are still open.
	if open := rig.served.liveSockets.all(); len(open) != 0 {
		t.Fatalf("%d sockets in the server's set after its wait returned", len(open))
	}
	for i, client := range serving {
		if code, _ := client.closeCode(t); code != gws.CloseServiceRestart {
			t.Errorf("socket %d, open at the signal, closed with %d, want 1012", i, code)
		}
	}
}

// dialLiveSocketAsAlice opens the live socket at url as alice, on a page's own goroutine, so it
// calls no t method, and answers the socket with release, which closes it. The handshake has no
// bound of its own (HandshakeTimeout 0, where gorilla's DefaultDialer gives it 45 s): the test's
// wait for the page's run bounds it, by the test binary's deadline. ctx ends the connect, and
// until release its end closes the connection, which ends a handshake still waiting for the
// upgrade's answer, as gorilla does not, and a read of the socket afterwards. release also drops
// that hold on ctx, so a page that opens many sockets keeps none of them past its own close.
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

// endsWithServiceRestart reads conn until Dispatch ends it, answering nil for a close with 1012
// (service restart) and an error for any other end. It sets no read deadline of its own: the
// test's wait for the page's run (testwait.Receive) bounds it by the test binary's deadline, and
// the page's context ending closes conn (dialLiveSocketAsAlice).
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

const agentSubscriptionExitWarning = "dispatch: stopped waiting for agent-stream subscriptions at exit"

//nolint:paralleltest // it swaps the process-wide default logger (captureLog, logtest.SetDefault).
func TestDispatchAgentSubscriptionsStopWaitingAtExitDeadline(t *testing.T) {
	testnats.RequireSocketQueues(t)
	_, url := testnats.Start(t)
	hold := testnats.StartHandshakeHold(t, url)
	conn := dialShutdownAgentStream(t, hold.URL())
	rig := newLiveSocketRig(t, testServerOptions{agentStream: agentstream.NewNATS(conn)}, nil)
	// Keep one agent view on each of two sockets, so the warning has to count both.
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
	// Release only after the shutdown is parked in the socket join. A shutdown that skips the
	// wait cannot race the release and pass.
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

// heldAgentUnsubscribe only holds the return from a successful NATS unsubscribe.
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

// dialShutdownAgentStream takes the same options as cmd/dispatch's agent-stream connection.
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
