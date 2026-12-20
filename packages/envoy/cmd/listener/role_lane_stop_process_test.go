package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The process rows of the stop rule: each starts a listener process (startRoleLaneListeners)
// against a NATS server behind the stall proxy (startStallProxy), has its role lane hold role
// messages, stops it with SIGTERM, as a deploy does, and reads what the stopped process left: the
// stream, the role's kept lane, each session's relay, the listener's lines, the delivery
// exceptions, and the delivery outcome counter, which the process's last line carries
// (shutdownListener), since the stop counts its ends once /metrics no longer serves.
//
// The full-stream row compares its real exception with the committed fixture's field
// names and value types: the captured exception as Biome formats it, with the same fields
// and values. The daemon's separate notice-consumer test reads that fixture through
// rehold; no process row copies that decoder. The unknown-outcome rows require no
// exception publication, so there is nothing for a consumer to read.

// stopRowMessages is how many role messages each row has the listener hold at the stop.
const stopRowMessages = 12

// laneStopRig is one row's listener process behind its stall proxy, with the role it holds messages
// of, the role's holder (empty for a role nobody claims), the stand-in that answers every
// session's relay, a client of the server's own, and the delivery exceptions the listener
// published.
type laneStopRig struct {
	t         *testing.T
	uri       string
	proxy     *forcedProxy
	listener  *listenerProcess
	standIn   *burstStandIn
	role      string
	holder    string
	client    *bus.Client
	publisher *natsgo.Conn

	mu                sync.Mutex
	relayed           map[string]map[string]int
	exceptions        [][]byte
	exceptionBarriers chan string
	stopRenew         func()
}

// newLaneStopRig starts a listener process as machine behind a stall proxy, with env added to its
// environment, and, when claimed, registers a session through it that claims the rig's role.
func newLaneStopRig(t *testing.T, machine string, env []string, claimed bool) *laneStopRig {
	t.Helper()
	return newLaneStopRigOf(t, cmdtest.Build(t, "envoy-listener"), machine, env, claimed)
}

// newLaneStopRigOf is newLaneStopRig with binary, a test build of the listener.
func newLaneStopRigOf(t *testing.T, binary, machine string, env []string, claimed bool) *laneStopRig {
	t.Helper()
	uri := testnats.URL(t)
	r := &laneStopRig{t: t, uri: uri, proxy: startStallProxy(t, uri), relayed: map[string]map[string]int{}, exceptionBarriers: make(chan string, 1)}
	r.standIn = startBurstStandIn(t, uri, 8*stopRowMessages)
	r.listener = startRoleLaneListenersOf(t, binary, r.proxy.url, env, machine)[0]
	r.role = machine + "-" + id.New()
	if claimed {
		r.holder = claimRoleThrough(t, r.listener, r.role)
		r.stopRenew = keepRegistered(t, r.listener, r.holder)
	}
	r.client = connectPublisher(t, uri)
	r.publisher = testnats.Connect(t, uri)
	t.Cleanup(r.publisher.Close)
	exceptions, err := r.client.Conn.Subscribe(bus.ExceptionTopicPrefix+contracts.RoleTopicPrefix+">", func(msg *natsgo.Msg) {
		if marker := msg.Header.Get("X-Test-Exception-Barrier"); marker != "" {
			r.exceptionBarriers <- marker
			return
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		r.exceptions = append(r.exceptions, msg.Data)
	})
	if err != nil {
		t.Fatalf("subscribe to the role lanes' delivery exceptions: %v", err)
	}
	t.Cleanup(func() { _ = exceptions.Unsubscribe() })
	if err := r.client.Conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the exception subscription: %v", err)
	}
	ctx := t.Context()
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case frame := <-r.standIn.frames:
				r.mu.Lock()
				if r.relayed[frame.sessionID] == nil {
					r.relayed[frame.sessionID] = map[string]int{}
				}
				r.relayed[frame.sessionID][frame.eventID]++
				r.mu.Unlock()
			}
		}
	}()
	return r
}

// messages builds count new role messages of the rig's role, for the row to publish (publish)
// once its stall policy names them.
func (r *laneStopRig) messages(count int) []contracts.Envelope {
	items := make([]contracts.Envelope, count)
	for i := range items {
		items[i] = newEnvelope("agent", contracts.RoleTopicPrefix+r.role, fmt.Sprintf("stop row message %d", i))
	}
	return items
}

// publish publishes each of items on the role's lane over core NATS, as a session on its own
// connection does, and flushes.
func (r *laneStopRig) publish(items []contracts.Envelope) {
	r.t.Helper()
	for _, item := range items {
		data, err := json.Marshal(item)
		if err != nil {
			r.t.Fatalf("marshal a role message: %v", err)
		}
		if err := r.publisher.Publish(item.Topic, data); err != nil {
			r.t.Fatalf("publish a role message on %s: %v", item.Topic, err)
		}
	}
	if err := r.publisher.FlushWithContext(testwait.Context(r.t)); err != nil {
		r.t.Fatalf("flush the role messages: %v", err)
	}
}

// awaitHeld waits until the listener holds each of items for another delivery attempt, as the
// first hold of each says (roleHeldLine), and returns those lines.
func (r *laneStopRig) awaitHeld(items []contracts.Envelope) map[string]map[string]any {
	r.t.Helper()
	return testwait.Until(r.t, fmt.Sprintf("the listener to hold each of the %d role messages", len(items)), func() (map[string]map[string]any, bool) {
		held := map[string]map[string]any{}
		for _, item := range items {
			for _, record := range listenerEventRecords(r.listener, item.EventID) {
				if record["msg"] == roleHeldLine {
					held[item.EventID] = record
				}
			}
		}
		return held, len(held) == len(items)
	})
}

// stop sends the listener SIGTERM, waits for it to exit after its ordered shutdown, and returns
// its output.
func (r *laneStopRig) stop() string {
	r.t.Helper()
	if r.stopRenew != nil {
		r.stopRenew()
	}
	r.listener.Terminate(r.t)
	r.listener.WaitExit(r.t, "SIGTERM")
	output := r.listener.Output.String()
	if !strings.Contains(output, "envoy-listener shutdown complete") {
		r.t.Fatalf("the listener did not finish its ordered shutdown:\n%s", output)
	}
	return output
}

// stopCounts is the delivery outcome counter the stopped listener's last line carries, read for
// the stop rule's three labels: each is -1 where the counter never counted it.
func (r *laneStopRig) stopCounts(output string) map[string]int64 {
	r.t.Helper()
	var delivered string
	found := false
	for line := range strings.SplitSeq(output, "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) != nil || record["msg"] != "envoy-listener shutdown complete" {
			continue
		}
		delivered, found = record["delivered"].(string)
	}
	if !found {
		r.t.Fatalf("the listener's last line carries no delivery outcome counter (delivered):\n%s", output)
	}
	r.t.Logf("the stopped listener's delivery outcome counter:\n%s", strings.TrimSpace(delivered))
	counts := map[string]int64{}
	for _, status := range []string{roleStopUnstoredStatus, roleStopUnknownStatus, roleStopUntakenStatus} {
		counts[status] = counterValue(r.t, delivered, fmt.Sprintf(`envoy_messages_delivered_total{delivery_status=%q}`, status))
	}
	return counts
}

// endsOf is the lines the listener ended item with: kept on its role's kept lane, forwarded, or
// the stop rule's line (roleHeldUnkeptLine).
func (r *laneStopRig) endsOf(item contracts.Envelope) (kept, forwarded int, stopRule []map[string]any) {
	for _, record := range listenerEventRecords(r.listener, item.EventID) {
		switch record["msg"] {
		case keptLine:
			kept++
		case hourForwardLine:
			forwarded++
		case roleHeldUnkeptLine:
			stopRule = append(stopRule, record)
		}
	}
	return kept, forwarded, stopRule
}

// requireStopRuleLine fails the row unless line is the stop rule's ERROR line of item, naming its
// event id, its message id (the Nats-Msg-Id its keep went under) and the rig's role, with status as
// its delivery_status.
func (r *laneStopRig) requireStopRuleLine(item contracts.Envelope, line map[string]any, status string) {
	r.t.Helper()
	if line["level"] != "ERROR" || line["event_id"] != item.EventID || line["delivery_status"] != status ||
		line["role"] != r.role || line["msg_id"] != bus.KeptMsgID(item.DedupeKey, r.role) {
		r.t.Fatalf("the stop rule's line for %s is %v, want it at ERROR naming its event id, delivery_status %s, role %s and msg_id %s",
			item.EventID, line, status, r.role, bus.KeptMsgID(item.DedupeKey, r.role))
	}
}

// requireKeptOnce fails the row unless item ended kept, once, with no other end.
func (r *laneStopRig) requireKeptOnce(item contracts.Envelope) {
	r.t.Helper()
	kept, forwarded, stopRule := r.endsOf(item)
	if kept != 1 || forwarded != 0 || len(stopRule) != 0 {
		r.t.Fatalf("message %s ended kept %d times, forwarded %d times and under the stop rule %d times, want kept once and nothing else; its lines: %v",
			item.EventID, kept, forwarded, len(stopRule), listenerEventRecords(r.listener, item.EventID))
	}
}

// relayedTo is how often each session's relay handed the stand-in a copy of eventID.
func (r *laneStopRig) relayedTo(sessionID, eventID string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.relayed[sessionID][eventID]
}

// publishedExceptions waits for a marker on the same callback subscription after
// the listener exits. A flush alone cannot order completion of that callback.
func (r *laneStopRig) publishedExceptions() [][]byte {
	r.t.Helper()
	marker := id.New()
	msg := &natsgo.Msg{Subject: bus.ExceptionTopicPrefix + contracts.RoleTopicPrefix + r.role, Data: []byte(marker), Header: natsgo.Header{"X-Test-Exception-Barrier": {marker}}}
	if err := r.client.Conn.PublishMsg(msg); err != nil {
		r.t.Fatal(err)
	}
	if err := r.client.Conn.FlushWithContext(testwait.Context(r.t)); err != nil {
		r.t.Fatal(err)
	}
	if got := testwait.Receive(r.t, "the exception callback to read its post-exit marker", r.exceptionBarriers); got != marker {
		r.t.Fatalf("exception callback barrier=%q, want %q", got, marker)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([][]byte(nil), r.exceptions...)
}

// noStopRuleCounts fails the row when the stopped listener counted any end under the stop rule.
func (r *laneStopRig) noStopRuleCounts(counts map[string]int64) {
	r.t.Helper()
	for status, count := range counts {
		if count != -1 {
			r.t.Fatalf("the delivery outcome counter counts %s %d, want none: %v", status, count, counts)
		}
	}
}

// toHolder reports whether op publishes on the agent subject of the rig's holder: a forward.
func (r *laneStopRig) toHolder(op natsClientOp) bool {
	return op.subject() == contracts.LegacyAgentSubject(r.holder)
}

// toKeptLane reports whether op publishes on the rig's role's kept lane: a keep.
func (r *laneStopRig) toKeptLane(op natsClientOp) bool {
	return op.subject() == bus.KeptRoleSubject(r.role)
}

// names reports whether op's payload carries item's event id.
func names(op natsClientOp, item contracts.Envelope) bool {
	return bytes.Contains(op.payload, []byte(item.EventID))
}

// A listener process stopped while its role lane holds 12 role messages keeps each one on its
// role's kept lane, or forwards it, and ends none otherwise. The proxy swallows every forward to
// the role's holder until just before the stop, so each forward's outcome is unknown and each
// message is held pinned to the holder; the stall is then lifted, so each message's forward once
// more, at the stop or on a retry just before it, reaches the stream and ends it forwarded. A
// message whose forward once more is still unknown at the stop is not kept
// (TestAMessageWhoseForwardOnceMoreAtTheStopIsUnknownIsNotKept). Without the stop's end of held
// messages - a listener that drops the messages its lane holds at the stop - no message ends, and
// the row names each one with no end.
func TestAListenerProcessStoppedWhileItHoldsRoleMessagesKeepsOrForwardsEach(t *testing.T) {
	// Not parallel: each held message ends under the stop's 1.75 s deadline (roleForwarder.keepBy), which listener processes beside it would spend.
	r := newLaneStopRig(t, "stop-holds", nil, true)
	var lifted atomic.Bool
	var passed atomic.Int32
	var attemptsMu sync.Mutex
	attempts := map[string]int{}
	r.proxy.onRoleUnsubscribe(func() { lifted.Store(true) })
	r.proxy.stallWith(func(op natsClientOp) stallAct {
		if r.toHolder(op) {
			var item contracts.Envelope
			if json.Unmarshal(op.body(), &item) == nil {
				attemptsMu.Lock()
				attempts[item.EventID]++
				attemptsMu.Unlock()
			}
			if lifted.Load() {
				passed.Add(1)
			}
		}
		if r.toHolder(op) && !lifted.Load() {
			return stallSwallow
		}
		return stallPass
	})
	items := r.messages(stopRowMessages)
	r.publish(items)
	r.awaitHeld(items)
	attemptsMu.Lock()
	before := make(map[string]int, len(attempts))
	for event, count := range attempts {
		before[event] = count
	}
	attemptsMu.Unlock()
	testwait.Until(t, "r3_stop_unsub: one further proxy-observed attempt of every held message before SIGTERM", func() (int, bool) {
		attemptsMu.Lock()
		defer attemptsMu.Unlock()
		seen := 0
		for _, item := range items {
			if attempts[item.EventID] > before[item.EventID] {
				seen++
			}
		}
		return seen, seen == len(items)
	})
	if n := passed.Load(); n != 0 {
		t.Fatalf("r3_stop_unsub: %d forwards passed before SIGTERM, want zero", n)
	}

	output := r.stop()

	for _, item := range items {
		kept, forwarded, stopRule := r.endsOf(item)
		if kept+forwarded != 1 || len(stopRule) != 0 {
			t.Errorf("message %s ended kept %d times, forwarded %d times and under the stop rule %d times, want kept or forwarded once; its lines: %v",
				item.EventID, kept, forwarded, len(stopRule), listenerEventRecords(r.listener, item.EventID))
		}
	}
	if stored := storedOnSubjects(t, r.client, contracts.LegacyAgentSubject(r.holder), r.holder) + storedOnSubjects(t, r.client, bus.KeptRoleSubject(r.role), r.role); stored != stopRowMessages {
		t.Errorf("the holder's subject and the role's kept lane hold %d copies, want %d, one of each message", stored, stopRowMessages)
	}
	r.noStopRuleCounts(r.stopCounts(output))
	if exceptions := r.publishedExceptions(); len(exceptions) != 0 {
		t.Errorf("the listener published %d delivery exceptions, want none: %v", len(exceptions), exceptions)
	}
}

// A listener process stopped with a full stream ends each held message it knows is unstored under
// the stop rule. The stream is full before the messages come: it refuses every forward (10077,
// maximum bytes exceeded), which holds each message and proves no copy was stored, and every keep
// at the stop. Once each message's first forward has left the listener, the proxy swallows every
// read of the role's claim, which each later attempt makes before its forward, and the row stops
// the listener once every message's next attempt waits on that read: the stop cuts those reads and
// finds no forward in flight, since a forward it cut would leave a copy possible
// (forwardProvesNoCopy) and end its message stop_unknown. The listener is the held-windows build
// (heldWindowsListenerBinary), so a swallowed read lasts until the stop cuts it however slowly the
// machine runs; that build sets none of the stop's own bounds (roleForwarder.keepBy, the keep's
// window, the drain's waits), which keep their production values. Each message ends with one ERROR
// line that names its event id, its message id and its role, and one delivery_failed exception
// that names it, in the shape the Legion daemon's consumer reads; the count stop_unstored is 12.
// Without the stop rule each ends with the line alone: no count, no exception.
func TestAListenerProcessStoppedWithAFullStreamEndsEachKnownUnstoredMessageUnderTheStopRule(t *testing.T) {
	// Not parallel: each held message ends under the stop's 1.75 s deadline (roleForwarder.keepBy), which listener processes beside it would spend.
	r := newLaneStopRigOf(t, heldWindowsListenerBinary(t), "stop-full", []string{bus.StreamMaxBytesEnvVar + "=" + fmt.Sprint(fullStreamMaxBytes)}, true)
	bustest.FillStream(t, r.client)
	items := r.messages(stopRowMessages)
	claimRead := "$JS.API.DIRECT.GET.KV_" + bus.RoleClaimBucket + "." + testnats.KVSubject(bus.RoleClaimBucket, r.role)
	firstForwarded := map[string]bool{}
	r.proxy.stallWith(func(op natsClientOp) stallAct {
		if r.toHolder(op) {
			for _, item := range items {
				if names(op, item) {
					firstForwarded[item.EventID] = true
				}
			}
		}
		if op.subject() == claimRead && len(firstForwarded) == len(items) {
			return stallSwallow
		}
		return stallPass
	})
	r.publish(items)
	for event, line := range r.awaitHeld(items) {
		if !strings.Contains(fmt.Sprint(line["error"]), bus.ErrStreamFull.Error()) {
			t.Fatalf("message %s is held for %v, want the full stream", event, line["error"])
		}
	}
	testwait.Until(t, "each message's next attempt to wait on its read of the role's claim", func() (int, bool) {
		waiting := r.proxy.stalledCount()
		return waiting, waiting == len(items)
	})

	output := r.stop()

	for _, item := range items {
		kept, forwarded, stopRule := r.endsOf(item)
		if kept != 0 || forwarded != 0 || len(stopRule) != 1 {
			t.Fatalf("message %s ended kept %d times, forwarded %d times and under the stop rule %d times, want under the stop rule once; its lines: %v",
				item.EventID, kept, forwarded, len(stopRule), listenerEventRecords(r.listener, item.EventID))
		}
		r.requireStopRuleLine(item, stopRule[0], roleStopUnstoredStatus)
	}
	if counts := r.stopCounts(output); counts[roleStopUnstoredStatus] != stopRowMessages || counts[roleStopUnknownStatus] != -1 || counts[roleStopUntakenStatus] != -1 {
		t.Fatalf("the delivery outcome counter counts %v (-1: never counted), want %s %d and nothing else of the stop rule", counts, roleStopUnstoredStatus, stopRowMessages)
	}
	exceptions := r.publishedExceptions()
	excepted := map[string]int{}
	for _, raw := range exceptions {
		exception := assertStopExceptionFixtureShape(t, raw)
		if exception.Reason != "delivery_failed" || exception.OriginalTopic != contracts.RoleTopicPrefix+r.role {
			t.Fatalf("an exception names reason %q and topic %q, want delivery_failed on %s", exception.Reason, exception.OriginalTopic, contracts.RoleTopicPrefix+r.role)
		}
		excepted[exception.EventID]++
	}
	for _, item := range items {
		if excepted[item.EventID] != 1 {
			t.Errorf("message %s has %d delivery_failed exceptions, want one", item.EventID, excepted[item.EventID])
		}
	}
	if len(exceptions) != stopRowMessages {
		t.Errorf("the listener published %d delivery exceptions, want %d", len(exceptions), stopRowMessages)
	}
	if stored := storedOnSubjects(t, r.client, contracts.LegacyAgentSubject(r.holder), r.holder) + storedOnSubjects(t, r.client, bus.KeptRoleSubject(r.role), r.role); stored != 0 {
		t.Errorf("the stream holds %d copies on the holder's subject and the role's kept lane, want none", stored)
	}
}

// A listener process stopped while the outcome of one message's forward is unknown sends no
// delivery_failed for it. The proxy passes that message's first forward to the stream and
// withholds the stream's acknowledgement, and withholds it for each forward once more, so the
// message is held pinned to the holder and makes no keep at the stop. The other 11 messages are
// not stalled: each is forwarded before the stop. That message ends with one ERROR line and the
// count stop_unknown of 1, and the listener publishes no exception at all; the holder's relay
// delivers the copy the stream stored once. A listener that counts every stop end as unstored
// publishes delivery_failed for it.
func TestAListenerProcessStoppedWhileAForwardsOutcomeIsUnknownSendsNoDeliveryFailed(t *testing.T) {
	// Not parallel: each held message ends under the stop's 1.75 s deadline (roleForwarder.keepBy), which listener processes beside it would spend.
	r := newLaneStopRig(t, "stop-forward-unknown", nil, true)
	items := r.messages(stopRowMessages)
	unknown := items[0]
	r.proxy.stallWith(func(op natsClientOp) stallAct {
		if r.toHolder(op) && names(op, unknown) {
			return stallWithholdAnswer
		}
		return stallPass
	})
	r.publish(items)
	r.awaitHeld(items[:1])
	testwait.Until(t, "the holder's relay to deliver the copy the stream stored of the message whose forward's outcome is unknown", func() (int, bool) {
		relayed := r.relayedTo(r.holder, unknown.EventID)
		return relayed, relayed >= 1
	})

	r.relayBarrier(r.holder)
	output := r.stop()

	kept, forwarded, stopRule := r.endsOf(unknown)
	if kept != 0 || forwarded != 0 || len(stopRule) != 1 {
		t.Fatalf("the message whose forward's outcome is unknown ended kept %d times, forwarded %d times and under the stop rule %d times, want under the stop rule once; its lines: %v",
			kept, forwarded, len(stopRule), listenerEventRecords(r.listener, unknown.EventID))
	}
	r.requireStopRuleLine(unknown, stopRule[0], roleStopUnknownStatus)
	for _, item := range items[1:] {
		if kept, forwarded, stopRule := r.endsOf(item); kept != 0 || forwarded != 1 || len(stopRule) != 0 {
			t.Fatalf("message %s ended kept %d times, forwarded %d times and under the stop rule %d times, want forwarded once; its lines: %v",
				item.EventID, kept, forwarded, len(stopRule), listenerEventRecords(r.listener, item.EventID))
		}
	}
	if counts := r.stopCounts(output); counts[roleStopUnknownStatus] != 1 || counts[roleStopUnstoredStatus] != -1 || counts[roleStopUntakenStatus] != -1 {
		t.Fatalf("the delivery outcome counter counts %v (-1: never counted), want %s 1 and nothing else of the stop rule", counts, roleStopUnknownStatus)
	}
	if exceptions := r.publishedExceptions(); len(exceptions) != 0 {
		t.Fatalf("the listener published %d delivery exceptions, want none: %v", len(exceptions), exceptions)
	}
	if relayed := r.relayedTo(r.holder, unknown.EventID); relayed != 1 {
		t.Errorf("the holder's relay delivered the stored copy %d times, want once", relayed)
	}
	r.requireOneCopyEach(contracts.LegacyAgentSubject(r.holder), items, "the holder's subject, which takes the 11 forwards and the one copy the stream stored of the message whose outcome is unknown,")
	if stored := storedOnSubjects(t, r.client, bus.KeptRoleSubject(r.role), r.role); stored != 0 {
		t.Errorf("the role's kept lane holds %d copies, want none: no message was kept", stored)
	}
}

// A listener process stopped while the outcome of one message's keep is unknown sends no
// delivery_failed for it. No forward is made: the role has no holder, so each message is kept at
// once, and the proxy swallows every keep until just before the stop, so each message is held for
// its keep. That message's keep the proxy passes to the stream throughout, withholding the stream's
// acknowledgement, until the stop's deadline runs out with the keep in flight. That message ends
// with one ERROR line and the count stop_unknown of 1, and the listener publishes no exception at
// all; the other 11 are kept once the stall is lifted. Once the stopped listener is gone, a session
// that takes the role through another listener is handed the role's kept lane, and its relay
// delivers each kept copy once, that message's among them. A listener that counts every stop end
// as unstored publishes delivery_failed for it.
func TestAListenerProcessStoppedWhileAKeepsOutcomeIsUnknownSendsNoDeliveryFailed(t *testing.T) {
	// Not parallel: each held message ends under the stop's 1.75 s deadline (roleForwarder.keepBy), which listener processes beside it would spend.
	r := newLaneStopRig(t, "stop-keep-unknown", nil, false)
	items := r.messages(stopRowMessages)
	unknown := items[0]
	var lifted atomic.Bool
	r.proxy.stallWith(func(op natsClientOp) stallAct {
		switch {
		case r.toKeptLane(op) && names(op, unknown):
			return stallWithholdAnswer
		case r.toKeptLane(op) && !lifted.Load():
			return stallSwallow
		}
		return stallPass
	})
	r.publish(items)
	r.awaitHeld(items)
	lifted.Store(true)

	output := r.stop()

	kept, forwarded, stopRule := r.endsOf(unknown)
	if kept != 0 || forwarded != 0 || len(stopRule) != 1 {
		t.Fatalf("the message whose keep's outcome is unknown ended kept %d times, forwarded %d times and under the stop rule %d times, want under the stop rule once; its lines: %v",
			kept, forwarded, len(stopRule), listenerEventRecords(r.listener, unknown.EventID))
	}
	r.requireStopRuleLine(unknown, stopRule[0], roleStopUnknownStatus)
	for _, item := range items[1:] {
		r.requireKeptOnce(item)
	}
	if counts := r.stopCounts(output); counts[roleStopUnknownStatus] != 1 || counts[roleStopUnstoredStatus] != -1 || counts[roleStopUntakenStatus] != -1 {
		t.Fatalf("the delivery outcome counter counts %v (-1: never counted), want %s 1 and nothing else of the stop rule", counts, roleStopUnknownStatus)
	}
	if exceptions := r.publishedExceptions(); len(exceptions) != 0 {
		t.Fatalf("the listener published %d delivery exceptions, want none: %v", len(exceptions), exceptions)
	}
	if stored := storedOnSubjects(t, r.client, bus.KeptRoleSubject(r.role), r.role); stored != stopRowMessages {
		t.Fatalf("the role's kept lane holds %d copies, want %d: the 11 kept and the one whose keep was not acknowledged", stored, stopRowMessages)
	}

	next := startRoleLaneListeners(t, r.uri, nil, "stop-keep-unknown-next")[0]
	nextHolder := claimRoleThrough(t, next, r.role)
	keepRegistered(t, next, nextHolder)
	testwait.Until(t, fmt.Sprintf("the next holder's relay to deliver each of the %d kept copies", stopRowMessages), func() (int, bool) {
		delivered := 0
		for _, item := range items {
			if r.relayedTo(nextHolder, item.EventID) > 0 {
				delivered++
			}
		}
		return delivered, delivered == stopRowMessages
	})
	r.relayBarrier(nextHolder)
	r.requireOneCopyEach(contracts.LegacyAgentSubject(nextHolder), items, "the next holder's subject, which takes one copy of each of the 12 kept,")
	for _, item := range items {
		if relayed := r.relayedTo(nextHolder, item.EventID); relayed != 1 {
			t.Errorf("the next holder's relay delivered message %s %d times, want once", item.EventID, relayed)
		}
	}
}

// A listener process stopped while its role lane's handler is held past the lane's drain
// (stopLaneDrain) counts the messages the drain leaves in the lane's subscription. Nobody claims
// the role, so the handler keeps each message it takes, and the proxy swallows every keep: each
// takes the handler the keep's whole window, while the messages behind it wait in the
// subscription. The drain ends with messages untaken, and the listener logs one ERROR line that
// gives their count, counts stop_untaken by that number and publishes no exception; every message
// it took ends under the stop rule as unknown, since a keep nothing answered may have been stored.
// Without the count, or the line, the row fails.
func TestAListenerProcessStoppedWithRoleMessagesItsDrainLeavesUntakenCountsThem(t *testing.T) {
	// Not parallel: the lane's drain ends at stopLaneDrain, and listener processes beside it would move how many messages it leaves.
	r := newLaneStopRig(t, "stop-untaken", nil, false)
	r.proxy.stallWith(func(op natsClientOp) stallAct {
		if r.toKeptLane(op) {
			return stallSwallow
		}
		return stallPass
	})
	items := r.messages(stopRowMessages)
	r.publish(items)
	testwait.Until(t, "the role lane's handler to take the first message and the proxy to swallow its keep", func() (int, bool) {
		stalled := r.proxy.stalledCount()
		return stalled, stalled >= 1 && countRecords(r.listener, "listener received", func(record map[string]any) bool {
			return record["topic"] == contracts.RoleTopicPrefix+r.role
		}) >= 1
	})

	output := r.stop()

	undrained := linesIn(output, roleLaneUndrainedLine, nil)
	if len(undrained) != 1 || undrained[0]["level"] != "ERROR" || undrained[0]["delivery_status"] != roleStopUntakenStatus {
		t.Fatalf("the drain's lines are %v, want one at ERROR as %s:\n%s", undrained, roleStopUntakenStatus, output)
	}
	pending, _ := undrained[0]["pending"].(float64)
	if pending < 1 {
		t.Fatalf("the drain left %v messages untaken, want some: the handler was held past it:\n%s", undrained[0]["pending"], output)
	}
	counts := r.stopCounts(output)
	if counts[roleStopUntakenStatus] != int64(pending) || counts[roleStopUnstoredStatus] != -1 {
		t.Fatalf("the delivery outcome counter counts %v (-1: never counted), want %s %d, the drain's own count, and no %s", counts, roleStopUntakenStatus, int64(pending), roleStopUnstoredStatus)
	}
	untaken, unended := 0, 0
	for _, item := range items {
		received := false
		for _, record := range listenerEventRecords(r.listener, item.EventID) {
			received = received || record["msg"] == "listener received"
		}
		kept, forwarded, stopRule := r.endsOf(item)
		switch {
		case !received:
			untaken++
		case kept+forwarded+len(stopRule) == 0:
			unended++
		case len(stopRule) == 1:
			r.requireStopRuleLine(item, stopRule[0], roleStopUnknownStatus)
		default:
			t.Errorf("message %s ended kept %d times, forwarded %d times and under the stop rule %d times, want under the stop rule once", item.EventID, kept, forwarded, len(stopRule))
		}
	}
	t.Logf("the drain counted %v untaken: %d of the %d messages were never taken, and %d taken ones ended with no line", pending, untaken, len(items), unended)
	if unended != 0 {
		t.Fatalf("%d taken messages ended without their own line, want none:\n%s", unended, output)
	}
	if int64(pending) != int64(untaken) || counts[roleStopUntakenStatus] != int64(untaken) {
		t.Fatalf("the drain counted %v untaken and the counter counted %d, want the %d messages never taken:\n%s",
			pending, counts[roleStopUntakenStatus], untaken, output)
	}
	if exceptions := r.publishedExceptions(); len(exceptions) != 0 {
		t.Fatalf("the listener published %d delivery exceptions, want none: %v", len(exceptions), exceptions)
	}
}

func (r *laneStopRig) relayBarrier(sessionID string) {
	r.t.Helper()
	subject := contracts.LegacyAgentSubject(sessionID)
	marker := newEnvelope("agent", subject, "a consumer delivery marker")
	ack, err := r.client.PublishStoredAck(testwait.Context(r.t), subject, marker, marker.EventID)
	if err != nil {
		r.t.Fatal(err)
	}
	testwait.Until(r.t, "the real session consumer to relay its stored marker", func() (int, bool) {
		n := r.relayedTo(sessionID, marker.EventID)
		return n, n == 1
	})
	awaitAcked(r.t, observeConsumers(r.t, r.uri), sessionID, ack.Sequence)
}

// requireOneCopyEach fails the row unless the stream holds exactly one copy of each of items on
// subject. It counts the copies by event id: relayBarrier stores its marker on the same subject,
// so a count of every message there would count the barrier too.
func (r *laneStopRig) requireOneCopyEach(subject string, items []contracts.Envelope, what string) {
	r.t.Helper()
	stored, err := readStored(testwait.Context(r.t), r.client, subject)
	if err != nil {
		r.t.Fatal(err)
	}
	copies := make(map[string]int, len(stored))
	for _, msg := range stored {
		var item contracts.Envelope
		if err := json.Unmarshal(msg.Data, &item); err != nil {
			r.t.Fatalf("decode the message stored at %d on %s: %v", msg.Sequence, subject, err)
		}
		copies[item.EventID]++
	}
	for _, item := range items {
		if copies[item.EventID] != 1 {
			r.t.Errorf("%s holds %d copies of message %s, want one", what, copies[item.EventID], item.EventID)
		}
	}
}
