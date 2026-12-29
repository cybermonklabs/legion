//go:build testhooks

package api

import (
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/agentstream"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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
