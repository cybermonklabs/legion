package main

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
)

// laneOnHarness opens a role lane over harness's server whose handler is handler, as main.go opens
// the listener's (bus.ConnectRoleLane), and returns a roleLane over it and forwards, for its drain.
func laneOnHarness(t *testing.T, harness listenerDeliveryHarness, handler natsgo.MsgHandler, forwards *roleForwarder) roleLane {
	t.Helper()
	client, _, err := bus.ConnectRoleLane([]string{harness.client.Conn.ConnectedUrl()}, "test-machine", handler,
		bus.WithRoleLaneCallbacks(forwards.pending.Add, forwards.pending.Done, roleLaneRefusal(harness.config.logger, nil)))
	if err != nil {
		t.Fatalf("open the role lane: %v", err)
	}
	t.Cleanup(client.Close)
	cleanupRoleForwarder(t, forwards)
	return roleLane{client: client, forwards: forwards, stopWatch: func() {}}
}

// The listener's stop keeps every role message its lane took or still holds while every forward
// slot is held. NATS refuses every forward, so the slots fill with held messages and the handler
// waits for a slot with the next, while the lane's subscription holds the rest. The drain stops the
// forwarder before it drains the lane, and releases the held messages to keep only once the lane's
// client has drained: the handler's wait ends, it keeps each message it takes, the drain takes
// every message the subscription held, and every message, held or not, is kept on the role's kept
// lane under held_at_shutdown. No held message's keep goes out before the handler's last keep: the
// stream's own sequence on the kept lane orders the keeps, so the order is read off the store and
// not off a clock (TestAHeldRoleMessageIsKeptOnlyOnceTheLaneHasDrained holds that order on its
// own).
func TestRoleLaneDrainKeepsEveryMessageWhileEverySlotIsHeld(t *testing.T) {
	// Not parallel: lane.drain gives the subscription 3 s to drain, then the held messages share a 1.75 s keep deadline.
	harness := newListenerDeliveryHarness(t)
	const (
		role     = "drain-every-slot-held"
		limit    = 8
		messages = 40
	)
	claimFor(t, harness, role, "ses_drain_every_slot")
	cfg := harness.config
	cfg.forwardRole = inlineForward(func(string, contracts.Envelope, string, time.Duration) error {
		return fmt.Errorf("%w: the connection was not back before the window ended", bus.ErrNotSent)
	})
	forwarder := newRoleForwarderLimited(cfg, limit)
	cleanupRoleForwarder(t, forwarder)
	cfg.roleForwards = forwarder
	lane := laneOnHarness(t, harness, coreNATSDeliveryHandler(cfg), forwarder)
	publisher := testnats.Connect(t, harness.client.Conn.ConnectedUrl())
	t.Cleanup(publisher.Close)
	published := make([]contracts.Envelope, messages)
	for i := range published {
		published[i] = publishRoleMessage(t, publisher, role, fmt.Sprintf("drained %d", i))
	}
	if err := publisher.Flush(); err != nil {
		t.Fatalf("flush the role messages: %v", err)
	}
	waitFor(t, fmt.Sprintf("%d messages held and the handler waiting with the next", limit), func() bool {
		logs := harness.logs.String()
		return strings.Count(logs, `"msg":"`+roleHeldLine+`"`) >= limit &&
			countLogged(logs, "listener received", published[limit].EventID) == 1
	})
	if taken := len(linesIn(harness.logs.String(), "listener received", nil)); taken != limit+1 {
		t.Fatalf("the handler took %d messages before the stop, want %d: the rest must still wait in the lane's subscription", taken, limit+1)
	}

	lane.drain(harness.config.logger, 3*time.Second)

	logs := harness.logs.String()
	if strings.Contains(logs, roleLaneUndrainedLine) || strings.Contains(logs, roleHeldUnkeptLine) {
		t.Fatalf("the drain lost role messages:\n%s", logs)
	}
	// The handler keeps every message it takes after the stop - the one it was waiting for a slot
	// for, and each the drain hands it - and the held ones are kept after the last of those: the
	// stream stores the keeps on the kept lane in the order they were made, and its sequence says
	// so to the message.
	keptAt := func(item contracts.Envelope) uint64 {
		kept := linesIn(logs, keptLine, map[string]any{"event_id": item.EventID})
		if len(kept) != 1 {
			t.Fatalf("message %s has kept lines %v, want one:\n%s", item.EventID, kept, logs)
		}
		sequence, ok := kept[0]["sequence"].(float64)
		if !ok {
			t.Fatalf("message %s's kept line names no sequence: %v", item.EventID, kept[0])
		}
		return uint64(sequence)
	}
	var lastHandlerKeep uint64
	for _, item := range published[limit:] {
		lastHandlerKeep = max(lastHandlerKeep, keptAt(item))
	}
	for i, item := range published[:limit] {
		if sequence := keptAt(item); sequence < lastHandlerKeep {
			t.Fatalf("held message %d %s was kept at sequence %d, before the handler's last keep at %d:\n%s", i, item.EventID, sequence, lastHandlerKeep, logs)
		}
	}
	for i, item := range published {
		kept := linesIn(logs, keptLine, map[string]any{"role": role, "event_id": item.EventID})
		if len(kept) != 1 || kept[0]["reason"] != string(roleKeptAtShutdown) {
			t.Fatalf("message %d %s: kept lines %v, want one naming %s:\n%s", i, item.EventID, kept, roleKeptAtShutdown, logs)
		}
	}
	if stored := storedOnSubjects(t, harness.client, bus.KeptRoleSubject(">"), role); stored != messages {
		t.Fatalf("the role's kept lane holds %d copies, want %d", stored, messages)
	}
}

// A drain that runs out logs at ERROR how many accepted role messages no handler
// took. The running callback owns its message and is excluded. The delivery
// outcome counter adds the same stop_untaken count, with no exception because
// these messages have no decoded identity.
func TestRoleLaneDrainLogsTheMessagesItLeavesUntaken(t *testing.T) {
	// Not parallel: the immediate-keep rows exercise the existing wall-clock stop deadline.
	t.Run("a running handler whose keep succeeds after the drain is not counted untaken", activeHandlerKeepIsNotUntaken)
	t.Run("copied_lane_values_report_once", copiedLaneValuesReportOnce)
	t.Run("decode_returns_balance_entry_and_leave", decodeReturnsBalanceEntryAndLeave)
	t.Run("post_cut_slow_consumer_gauge_stays_fixed", postCutSlowConsumerGaugeStaysFixed)
	t.Run("handler_keep_ends_at_keepBy", handlerKeepEndsAtKeepBy)
	t.Run("stopped redelivery keeps despite a canceled attempt context", stoppedRedeliveryKeepsWithLiveHandlerContext)
	harness := newListenerDeliveryHarness(t)
	release := make(chan struct{})
	let := sync.OnceFunc(func() { close(release) })
	var taken atomic.Int32
	forwarder := newRoleForwarderLimited(harness.config, 1)
	cleanupRoleForwarder(t, forwarder)
	lane := laneOnHarness(t, harness, func(*natsgo.Msg) {
		taken.Add(1)
		<-release
	}, forwarder)
	t.Cleanup(let)
	publisher := testnats.Connect(t, harness.client.Conn.ConnectedUrl())
	t.Cleanup(publisher.Close)
	probe := exceptionProbe(t, harness.client)
	const messages = 5
	for i := range messages {
		publishRoleMessage(t, publisher, "drain-untaken", fmt.Sprintf("untaken %d", i))
	}
	if err := publisher.Flush(); err != nil {
		t.Fatalf("flush the role messages: %v", err)
	}
	waitFor(t, "the handler to block on the first message", func() bool { return taken.Load() == 1 })
	waitFor(t, "the lane's subscription to hold the rest", func() bool {
		return lane.client.Conn.Stats().InMsgs >= messages
	})

	lane.drain(harness.config.logger, time.Second)

	undrained := linesIn(harness.logs.String(), roleLaneUndrainedLine, nil)
	if len(undrained) != 1 || undrained[0]["level"] != "ERROR" || undrained[0]["pending"] != float64(messages-1) || undrained[0]["delivery_status"] != roleStopUntakenStatus {
		t.Fatalf("the drain's ERROR lines are %v, want one naming %d pending as %s:\n%s", undrained, messages-1, roleStopUntakenStatus, harness.logs.String())
	}
	body := metricsBody(t, harness)
	if untaken := counterValue(t, body, deliveredSeries(roleStopUntakenStatus)); untaken != messages-1 {
		t.Fatalf("the delivery outcome counter counts %s %d, want %d:\n%s", roleStopUntakenStatus, untaken, messages-1, body)
	}
	noException(t, probe)
}

// A message the lane holds when the listener stops makes no keep at the stop: it parks, and keeps
// only once the lane's own client has drained (keepHeldNow). That is what leaves the lane's
// handler the window to keep the messages its subscription still holds, which go over the same
// main connection: a listener holding its bound has up to 4,096 held messages against them. Its
// forwards left nothing on the wire, so none of them may be stored and it is pinned to no holder:
// a message a forward of which may be stored is not kept at the stop
// (TestAMessageWhoseForwardOnceMoreAtTheStopIsUnknownIsNotKept).
func TestAHeldRoleMessageIsKeptOnlyOnceTheLaneHasDrained(t *testing.T) {
	// Not parallel: roleForwarder.keepHeldNow gives the parked message's keep a shared 1.75 s deadline.
	harness := newListenerDeliveryHarness(t)
	const role = "parked-until-drained"
	claimFor(t, harness, role, "ses_parked")
	cfg := harness.config
	cfg.forwardRole = inlineForward(func(string, contracts.Envelope, string, time.Duration) error {
		return fmt.Errorf("%w: the connection was not back before the window ended", bus.ErrNotSent)
	})
	forwarder := newRoleForwarderLimited(cfg, 1)
	cleanupRoleForwarder(t, forwarder)
	cfg.roleForwards = forwarder
	handler := coreNATSDeliveryHandler(cfg)
	item, msg := laneMessage(t, role, "parked-until-drained")

	handler(msg)
	waitFor(t, "the message to be held", func() bool {
		return countLogged(harness.logs.String(), roleHeldLine, item.EventID) >= 1
	})
	forwarder.stopHolding()

	// The stop alone keeps nothing: the message parks with its slot, and says so, and the kept lane
	// stays empty while the lane's handler would be keeping what its subscription holds. A parked
	// message's keep waits for keepHeldNow's release (roleForwarder.keepNow), which the test has not
	// made, so once it has parked no keep of it has been made and none can be until the release: the
	// release still standing is the read that proves it, with no span of quiet.
	waitFor(t, "the held message to park", func() bool {
		return countLogged(harness.logs.String(), roleParkedLine, item.EventID) == 1
	})
	select {
	case <-forwarder.keepNow:
		t.Fatal("the parked messages were released to keep before the lane drained")
	default:
	}
	if kept := countLogged(harness.logs.String(), keptLine, item.EventID); kept != 0 {
		t.Fatalf("the held message was kept %d times after the stop, before the lane drained:\n%s", kept, harness.logs.String())
	}
	if outstanding := forwarder.outstanding(); outstanding != 1 {
		t.Fatalf("%d role messages outstanding after the stop, want the 1 parked", outstanding)
	}
	assertNothingKept(t, harness.client, role)

	forwarder.keepHeldNow()
	forwarder.settled(t)

	kept := linesIn(harness.logs.String(), keptLine, map[string]any{"event_id": item.EventID})
	if len(kept) != 1 || kept[0]["reason"] != string(roleKeptAtShutdown) {
		t.Fatalf("the kept lines for %s are %v, want one naming %s:\n%s", item.EventID, kept, roleKeptAtShutdown, harness.logs.String())
	}
	if stored := storedOnSubjects(t, harness.client, bus.KeptRoleSubject(">"), role); stored != 1 {
		t.Fatalf("the role's kept lane holds %d copies, want 1", stored)
	}
}
