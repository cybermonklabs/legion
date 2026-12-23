package main

import (
	"os"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The markers around docs/architecture.md's list of the windows in which the binding-move estimate
// is wrong.
const (
	moveWindowsBegin = "<!-- binding-move-windows:begin -->"
	moveWindowsEnd   = "<!-- binding-move-windows:end -->"
)

// bindingMoveWindows is the windows R1 names for the binding-move estimate, by the ids the docs
// list them under.
var bindingMoveWindows = []string{
	"live-unseen-relay",
	"ended-recreated-undelivered",
	"registered-after-holder-seen",
	"second-unbound-process",
	"holder-never-relayed",
	"rebind-unseen-holder",
	"clustered-clock-skew",
}

// docsMoveWindows is the window ids docs/architecture.md lists between its markers: the first
// backquoted word of each line that opens "- `".
func docsMoveWindows(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(architectureDoc)
	if err != nil {
		t.Fatalf("read %s: %v", architectureDoc, err)
	}
	_, rest, begun := strings.Cut(string(raw), moveWindowsBegin)
	list, _, ended := strings.Cut(rest, moveWindowsEnd)
	if !begun || !ended {
		t.Fatalf("%s holds no list between %s and %s", architectureDoc, moveWindowsBegin, moveWindowsEnd)
	}
	var windows []string
	for line := range strings.Lines(list) {
		item, isItem := strings.CutPrefix(line, "- `")
		if !isItem {
			continue
		}
		window, _, closed := strings.Cut(item, "`")
		if !closed {
			t.Fatalf("the docs list's item %q names no window in backquotes", strings.TrimSpace(line))
		}
		windows = append(windows, window)
	}
	return windows
}

// windowSession is the W1 session's stand-in rule: the first copy of the setup message is left
// unanswered, so A's run pauses on it; the second, the pause's probe, is answered received alone,
// so the setup message still awaits its acknowledgement when that answer takes A's run to the full
// restart, which recreates the consumer (RestartAtFloor); every later copy of it is answered done;
// U is answered received and never done, at each listener; anything else is done.
type windowSession struct {
	setup, u string
	setups   int
}

func (s *windowSession) rule(frame listenertest.Frame) []string {
	data := string(frame.Msg.Data)
	switch {
	case strings.Contains(data, s.setup):
		s.setups++
		switch s.setups {
		case 1:
			return nil
		case 2:
			return []string{bus.RelayReplyReceived}
		}
	case strings.Contains(data, s.u):
		return []string{bus.RelayReplyReceived}
	}
	return listenertest.Done(frame)
}

// nextOf waits for the stand-in's next frame that carries text.
func nextOf(t *testing.T, standIn *listenertest.StandIn, text string) listenertest.Frame {
	t.Helper()
	for {
		if frame := standIn.Next(t); strings.Contains(string(frame.Msg.Data), text) {
			return frame
		}
	}
}

// W1, the live, unseen relay (Verification's l-v-move-windows). A relays a session; B, of A's
// machine id, starts with its bind held. With A's health probe held, A's run pauses on an
// unanswered setup frame and sends it again as its probe; the session's received to the probe
// takes A's run to the full restart, which recreates the consumer after B's start, and A is held
// before it pulls: the test's own read of the consumer finds it created after a server time read
// after B started, with nothing delivered. The test deletes A's machine durable, so B's bind finds
// no holder; B binds, keeps the consumer and is held before it pulls, each start having reported
// its boundary. A pulls again and the setup frame is completed. U, stored above both boundaries, is
// framed by A and answered received, never done; A's next request is held and its standing request
// expires; B pulls, and after U's acknowledgement wait the server sends U to B, which the session
// answers received. Before A's health probe goes on: U counts once as delivered at each listener,
// and B counts no binding move. The docs list every window of the estimate. Every step waits at a
// barrier or on an event; the acknowledgement and health intervals keep their production values.
func TestTheBindingMoveEstimateMissesALiveUnseenRelay(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	const machine, sessionID = "move-windows", "ses_move_windows"
	publisher := connectPublisher(t, uri)
	a := startMoveListener(t, uri, machine, false)
	session := &windowSession{setup: "setup of " + sessionID, u: "U of " + sessionID}
	standIn := listenertest.StartStandIn(t, testnats.Connect(t, uri), sessionID, session.rule)
	beat := startHeartbeat(t)
	beat.register(t, a.Port, consumerRegistration(sessionID, "epoch-1"))
	requireFrameOf(t, standIn, publisher, sessionID, "A relays "+sessionID)

	// B starts held at its bind, and A's health probe is held, so A does not hear of its loss.
	b := startMoveListener(t, uri, machine, true)
	health := a.Control.Arm(t, barrierListenerBeforeHealthCheck, listenertest.Selector{})
	afterB := serverNow(t, publisher)

	// A's run pauses on the unanswered setup frame and sends it again as its probe, under the
	// first copy's reply subject; the session's received to it takes the run to the full restart,
	// which recreates the consumer, and the run is held before it pulls from it.
	aStart := a.Control.Arm(t, barrierRelayAfterRestartBeforePull, listenertest.Selector{SessionID: sessionID})
	setupSeq := storeFor(t, publisher, contracts.LegacyAgentSubject(sessionID), session.setup)
	first := nextOf(t, standIn, session.setup)
	if probe := nextOf(t, standIn, session.setup); probe.Msg.Reply != first.Msg.Reply {
		t.Fatalf("UNKNOWN: the setup frame's second copy came on reply subject %s, want the probe's resend on the first copy's %s", probe.Msg.Reply, first.Msg.Reply)
	}
	aHeld := a.Control.AwaitReached(t, 0, aStart)
	if aHeld.Boundary == nil || !aHeld.Boundary.Created || aHeld.Boundary.LastSeq < setupSeq {
		t.Fatalf("UNKNOWN: A's start after its pause reported %+v, want a recreation that read the stream through the setup message at %d", aHeld.Boundary, setupSeq)
	}
	info := sessionConsumerInfo(t, publisher, sessionID)
	if !info.Created.After(afterB) || info.Delivered.Consumer != 0 {
		t.Fatalf("UNKNOWN: the consumer A recreated reads created %s, delivered %d; want created after the server's time %s read after B started, and nothing delivered", info.Created, info.Delivered.Consumer, afterB)
	}

	// The durable is deleted while A's probe is held, so B's bind finds no holder; B keeps the
	// consumer and is held before it pulls.
	a.Control.AwaitReached(t, 0, health)
	if err := publisher.JS().DeleteConsumer(bus.Stream, bus.ListenerDurable(machine), natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("delete A's machine durable: %v", err)
	}
	bStart := b.Control.Arm(t, barrierRelayAfterRestartBeforePull, listenertest.Selector{SessionID: sessionID})
	releaseFirstBind(t, b)
	bHeld := b.Control.AwaitReached(t, 0, bStart)
	if bHeld.Boundary == nil || bHeld.Boundary.Created {
		t.Fatalf("UNKNOWN: B's first start reported %+v, want the consumer A recreated kept", bHeld.Boundary)
	}

	// A pulls again: the setup frame comes as the recreated consumer's first delivery, under a new
	// reply subject, and is completed.
	a.Control.Release(t, aStart.ID)
	if again := nextOf(t, standIn, session.setup); again.Msg.Reply == first.Msg.Reply {
		t.Fatalf("UNKNOWN: the setup frame after the recreation came on the probe's reply subject %s", again.Msg.Reply)
	}
	testwait.Until(t, "the setup frame to be acknowledged", func() (uint64, bool) {
		floor := sessionConsumerInfo(t, publisher, sessionID).AckFloor.Stream
		return floor, floor >= setupSeq
	})

	// U, above both boundaries, is framed by A, through the request that sent the setup frame,
	// and answered received; A's next request is held, and the one standing expires.
	aPull := a.Control.Arm(t, barrierRelayBeforePull, listenertest.Selector{SessionID: sessionID})
	aReceived := processSeries(t, a, outcomeSeries(outcomeReceived))
	uSeq := storeFor(t, publisher, contracts.LegacyAgentSubject(sessionID), session.u)
	if uSeq <= aHeld.Boundary.LastSeq || uSeq <= bHeld.Boundary.LastSeq {
		t.Fatalf("UNKNOWN: U at %d is not above A's boundary %d and B's %d", uSeq, aHeld.Boundary.LastSeq, bHeld.Boundary.LastSeq)
	}
	nextOf(t, standIn, session.u)
	waitProcessSeries(t, a, outcomeSeries(outcomeReceived), aReceived+1)
	a.Control.AwaitReached(t, 0, aPull)

	// B pulls; after U's acknowledgement wait the server sends U to B's request, and the session
	// answers it received.
	b.Control.Release(t, bStart.ID)
	nextOf(t, standIn, session.u)
	waitProcessSeries(t, b, outcomeSeries(outcomeReceived), 1)

	// Both counts are read before A's health probe goes on.
	if got := processSeries(t, a, outcomeSeries(outcomeReceived)) - aReceived; got != 1 {
		t.Errorf("A counted %g receipts of U as delivered, want 1", got)
	}
	if got := processSeries(t, b, outcomeSeries(outcomeReceived)); got != 1 {
		t.Errorf("B counted %g receipts as delivered, want U's 1", got)
	}
	if got := processSeries(t, b, handoverReceiptsMetric); got != 0 {
		t.Errorf("B counted %g receipts after a hand-over, want none: U is above its boundary", got)
	}
	requireProcessMoves(t, b, 0, 0)
	a.Control.Release(t, health.ID)

	windows := docsMoveWindows(t)
	for _, window := range bindingMoveWindows {
		if !slices.Contains(windows, window) {
			t.Errorf("%s's list of the binding-move estimate's windows does not name %s; it names %v", architectureDoc, window, windows)
		}
	}
}
