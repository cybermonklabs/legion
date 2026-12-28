package api

import (
	"context"
	"fmt"
	"net"
	"sync"
	"testing"

	gws "github.com/gorilla/websocket"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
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

const agentSubscriptionExitWarning = "dispatch: stopped waiting for agent-stream subscriptions at exit"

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
