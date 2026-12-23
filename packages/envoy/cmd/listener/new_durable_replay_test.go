package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	replayMachine = "l24-new"
	replayRole    = "l24-role"
	replayHolder  = "ses_l24_holder"
)

type replayRig struct {
	processRig
	binary string
}

func startReplayRig(t *testing.T) *replayRig {
	t.Helper()
	_, uri := testnats.Start(t)
	publisher, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1), answeredRequests(t), startGuardAtGiveUp(t),
		bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	if err != nil {
		t.Fatalf("connect the publisher and create the stream: %v", err)
	}
	t.Cleanup(publisher.Close)
	rig := &replayRig{processRig: processRig{uri: uri, publisher: publisher, acks: watchAcks(t, uri), consumers: observeConsumers(t, uri)}, binary: aloneListenerBinary(t)}
	rig.readWakes(t)
	return rig
}

func (r *replayRig) start(t *testing.T, name string) *aloneListener {
	t.Helper()
	listener := startAloneListener(t, r.binary, r.uri, name, replayMachine)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("listener %s's output:\n%s", name, listener.Output.String())
		}
	})
	listener.waitHealthy(t)
	return listener
}

func replayRoleMessage(name string) contracts.Envelope {
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+replayRole, "publish.l24-"+name+"-"+id.New())
	item.SourceSession = "ses_l24_sender"
	return item
}

func (r *replayRig) storeRoleForward(t *testing.T, item contracts.Envelope) uint64 {
	t.Helper()
	forward := roleForward{item: item, sessionID: replayHolder}
	subject := contracts.LegacyAgentSubject(replayHolder)
	data, err := json.Marshal(forward.forwarded())
	if err != nil {
		t.Fatalf("encode the forward of %s: %v", item.EventID, err)
	}
	ack, err := r.publisher.JS().Publish(subject, data, natsgo.MsgId(forward.msgID(subject)))
	if err != nil {
		t.Fatalf("store the forward of %s on %s: %v", item.EventID, subject, err)
	}
	return ack.Sequence
}

func roleForwards(listener *listenerProcess, eventID string) int {
	return countRecords(listener, "listener role forwarded", func(record map[string]any) bool {
		return record["event_id"] == eventID
	})
}

func keptForwards(listener *listenerProcess, eventID string) int {
	return countRecords(listener, "listener role forwarded", func(record map[string]any) bool {
		_, kept := record["kept_at"]
		return record["event_id"] == eventID && kept
	})
}

func relayHandovers(listener *listenerProcess, sessionID, eventID string) int {
	return countRecords(listener, "listener session relay copied a role message to the role's kept lane: another session holds the role, or none does", func(record map[string]any) bool {
		return record["session_id"] == sessionID && record["event_id"] == eventID
	})
}

type storedMessage struct {
	what string
	seq  uint64
}

func (r *replayRig) requireNoAnswers(t *testing.T, listener *aloneListener, messages []storedMessage) {
	t.Helper()
	for _, message := range messages {
		if answers := r.acks.of(listener.durable, message.seq); len(answers) != 0 {
			t.Errorf("the durable of listener %s was answered for deliveries of %s, at stream sequence %d: %v; want none, since the durable was created after the stream stored it", listener.name, message.what, message.seq, answers)
		}
	}
}

func (r *replayRig) durableInfo(t *testing.T) *natsgo.ConsumerInfo {
	t.Helper()
	info, err := r.publisher.JS().ConsumerInfo(bus.Stream, bus.ListenerDurable(replayMachine))
	if err != nil {
		t.Fatalf("read the durable of %s: %v", replayMachine, err)
	}
	return info
}

func (r *replayRig) awaitAcknowledged(t *testing.T, floor uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the durable of %s to hold no message for an acknowledgement, with everything through stream sequence %d acknowledged", replayMachine, floor), func() (string, bool) {
		info := r.durableInfo(t)
		return fmt.Sprintf("%d held for an acknowledgement, ack floor %d", info.NumAckPending, info.AckFloor.Stream), info.NumAckPending == 0 && info.AckFloor.Stream >= floor
	})
}

func deliverPolicyName(policy natsgo.DeliverPolicy) string {
	name, err := policy.MarshalJSON()
	if err != nil {
		return err.Error()
	}
	return string(name)
}

// TestANewListenerDurableDoesNotReplayTheStream is check l24. Its rows run in order on one rig,
// each on what the row before it left, so a row runs only when the row before it passed: a row
// that failed can leave a message waiting out the agent wait's hour, which the next row's wait for
// the durable to hold nothing for an acknowledgement would never see end.
//
// Row a stores an agent message for a session with no record and a role message, and only then
// starts a listener under a machine id with no durable. The listener creates its durable, and the
// durable, read as soon as the listener is healthy, has delivered or holds no more messages than
// the stream stored after the two, though its filter takes both. The role message is stored on
// its holder's own subject, so the holder receives it through its own consumer, by one of two
// paths. The relay sends the frame when the claim it reads names the holder. When the claim names
// no session, the relay copies the frame to the role's kept lane in place of sending it, and the
// kept lane's walk forwards that copy to the holder (takeOverFrame), which stores it on the
// holder's subject again, at a later stream sequence. The row takes either path: it reads the
// holder's first frame, which must carry the role message; on the kept lane's path it waits for
// the walk's line, which says the lane's cursor is past the copy, so no walk after a pause and no
// sweep forwards it again; it waits until the holder's own consumer holds that frame and every
// message before it acknowledged, so neither the consumer's redelivery once its ack wait ends nor
// the relay's send again from the ack floor can come; and only then it stores a marker on the
// holder's subject and requires the marker as the next frame. The hand-over is at least once:
// the relay copies the frame and then acknowledges it, two steps, so a listener that stops
// between them, or an acknowledgement that fails, leaves the frame to be copied again, and the
// holder then receives a second frame of the same event, which this row, whose listener does
// neither, reads before the marker and fails on.
// The listener's durable delivers the marker too. It delivers in stream order, and the listener
// answers each delivery before it takes the next, having logged its "listener received" and
// stored any wake report of it first. So once the row has read the listener's answer to the
// marker, a durable that took either message stored before the start has been answered for it,
// and the row reads no such answer, no line of the listener's for the agent message and no wake
// report of its session. A durable that took the stored role message need write no line for it:
// a copy whose holder's consumer holds it is held for that consumer and decided before the
// handler logs anything (decideConsumerCopy), so the durable's answers are what show it took
// neither message.
// Row b stores an agent message for another session with no record and sends a role message to
// the role's holder after the start: the listener sends the agent message back for the wait,
// reports the wake at the delivery after it and forwards the role message, as any listener does,
// and its handler's "listener received" lines for the agent message are there, which is row a's
// control. Row c stops the listener, stores an agent message while no listener runs, and starts
// a listener under the same machine id: it binds the durable it finds, which keeps its cursor and
// its start, reports the wake of that message at the delivery after the wait, and takes no
// message its durable had passed already.
func TestANewListenerDurableDoesNotReplayTheStream(t *testing.T) {
	t.Parallel()
	rig := startReplayRig(t)
	stale := "ses_l24_stale_" + id.New()
	staleItem, staleSeq := rig.store(t, stale)
	staleRole := replayRoleMessage("before")
	staleRoleSeq := rig.storeRoleForward(t, staleRole)
	storedBefore := []storedMessage{
		{what: "the agent message for " + stale, seq: staleSeq},
		{what: "the forward of the role message " + staleRole.EventID, seq: staleRoleSeq},
	}
	before, err := rig.publisher.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream before the listener starts: %v", err)
	}

	listener := rig.start(t, "new")
	created := rig.durableInfo(t)
	after, err := rig.publisher.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream once the listener is healthy: %v", err)
	}
	holder := startSessionStandIn(t, rig.uri, replayHolder, answerDone)
	postListener(t, listener.port, "/v1/interests/subscribe", consumerRegistration(replayHolder, "epoch-1"))
	postListener(t, listener.port, "/v1/roles/set", `{"session_id":"`+replayHolder+`","role":"`+replayRole+`"}`)

	if !t.Run("a: a listener under a new machine id takes nothing stored before its start", func(t *testing.T) {
		if taken, since := created.Delivered.Consumer+created.NumPending, after.State.LastSeq-before.State.LastSeq; taken > since {
			t.Errorf("the durable the new listener created has delivered %d messages and holds %d to deliver, %d in all, where the stream stored %d after the two stored before its start; want no more than those",
				created.Delivered.Consumer, created.NumPending, taken, since)
		}
		frame := holder.receive(t, 1)[0]
		if frame.item.EventID != staleRole.EventID {
			t.Fatalf("the holder's first frame carries event %s at stream sequence %d, want the role message stored before the listener's start, %s", frame.item.EventID, frame.seq, staleRole.EventID)
		}
		relayed := frame.seq == staleRoleSeq
		if !relayed {
			testwait.Until(t, "the new listener's line that its kept lane forwarded "+staleRole.EventID, func() (int, bool) {
				kept := keptForwards(listener.listenerProcess, staleRole.EventID)
				return kept, kept > 0
			})
		}
		marker := rig.noneThroughMarkerOnceAcked(t, holder, replayHolder, frame.seq, "a marker after "+staleRole.EventID)
		rig.requireHeld(t, listener, marker.seq, 1)
		rig.requireAcknowledged(t, listener, marker.seq, 2)
		rig.requireNoAnswers(t, listener, storedBefore)
		listener.awaitOutput(t)
		if got := countRecords(listener.listenerProcess, "listener agent wake reported", func(record map[string]any) bool {
			return record["session_id"] == stale
		}); got != 0 {
			t.Errorf("the new listener logged listener agent wake reported %d times for %s, whose message was stored before it started, want never", got, stale)
		}
		if wakes := rig.storedWakes(t, stale); len(wakes) != 0 {
			t.Errorf("the stream holds %d wake reports for %s, whose message was stored before the listener started, want none", len(wakes), stale)
		}
		if got := aloneReceived(listener.listenerProcess, staleItem.EventID); got != 0 {
			t.Errorf("the new listener's durable handed it the message stored before its start %d times, want never", got)
		}
		kept := keptForwards(listener.listenerProcess, staleRole.EventID)
		handed := relayHandovers(listener.listenerProcess, replayHolder, staleRole.EventID)
		switch {
		case relayed && (handed != 0 || kept != 0):
			t.Errorf("the holder's relay sent it the role message stored before the listener's start, at stream sequence %d, and also copied it to the kept lane %d times, which forwarded it %d times; want neither, or the holder receives it twice", frame.seq, handed, kept)
		case !relayed && (handed == 0 || kept != 1):
			t.Errorf("the holder received the role message stored before the listener's start at stream sequence %d, not at %d where it was stored, where the holder's relay copied it to the kept lane %d times and the kept lane forwarded it %d times; want once for a copy the relay made", frame.seq, staleRoleSeq, handed, kept)
		}
		t.Logf("the holder received the role message stored before the listener's start once before the marker, at stream sequence %d: the relay copied it to the kept lane %d time(s) and the kept lane forwarded it %d time(s)", frame.seq, handed, kept)
		if info := rig.durableInfo(t); info.Config.DeliverPolicy != natsgo.DeliverNewPolicy {
			t.Errorf("the durable the new listener created has deliver policy %s, want \"new\"", deliverPolicyName(info.Config.DeliverPolicy))
		}
	}) {
		return
	}

	fresh := "ses_l24_fresh_" + id.New()
	freshRole := replayRoleMessage("after")
	var freshItem contracts.Envelope
	var freshSeq uint64
	if !t.Run("b: a message stored after the start is woken or forwarded as today", func(t *testing.T) {
		freshItem, freshSeq = rig.store(t, fresh)
		first := rig.requireWaited(t, listener, freshSeq)
		requireWakes(t, rig.storedWakes(t, fresh), 0)
		rig.acks.redeliverNow(t, first)
		rig.requireAcknowledged(t, listener, freshSeq, 2)
		requireWakes(t, rig.storedWakes(t, fresh), 1)
		listener.awaitOutput(t)
		requireWakeAfterOneWait(t, listener, freshItem)
		requireOneWakeLine(t, listener, freshItem, fresh)
		if got := aloneReceived(listener.listenerProcess, freshItem.EventID); got < 1 {
			t.Errorf("control: the new listener's handler took the message stored after its start %d times, want at least once", got)
		}
		if info := rig.durableInfo(t); info.Delivered.Consumer == 0 {
			t.Errorf("control: the durable has delivered no message, though the listener reported the wake of one stored after its start")
		}

		publish(t, rig.publisher, freshRole)
		if forwards := testwait.Until(t, "the new listener's line that it forwarded the role message sent after its start, "+freshRole.EventID, func() (int, bool) {
			forwards := roleForwards(listener.listenerProcess, freshRole.EventID)
			return forwards, forwards > 0
		}); forwards != 1 {
			t.Errorf("the new listener logged %d forwards of the role message sent after its start, want one", forwards)
		}
		copied, err := rig.publisher.JS().GetLastMsg(bus.Stream, contracts.LegacyAgentSubject(replayHolder))
		if err != nil {
			t.Fatalf("read the forward stored for %s: %v", replayHolder, err)
		}
		var forwarded contracts.Envelope
		if err := json.Unmarshal(copied.Data, &forwarded); err != nil || forwarded.EventID != freshRole.EventID {
			t.Errorf("the stream's last message for %s is %s, want the forward of %s", replayHolder, copied.Data, freshRole.EventID)
		}
		rig.awaitAcknowledged(t, copied.Sequence)
	}) {
		return
	}

	t.Run("c: a listener whose durable exists resumes from its cursor", func(t *testing.T) {
		before := rig.durableInfo(t)
		answered := rig.acks.of(listener.durable, freshSeq)
		listener.Terminate(t)
		listener.WaitExit(t, "SIGTERM")
		resumed := "ses_l24_resumed_" + id.New()
		item, seq := rig.store(t, resumed)

		restarted := rig.start(t, "restarted")
		after := rig.durableInfo(t)
		if !after.Created.Equal(before.Created) {
			t.Fatalf("the durable was created again at %s, want the one created at %s", after.Created, before.Created)
		}
		if after.Config.DeliverPolicy != before.Config.DeliverPolicy {
			t.Errorf("the restart moved the durable's deliver policy from %s to %s, want it kept", deliverPolicyName(before.Config.DeliverPolicy), deliverPolicyName(after.Config.DeliverPolicy))
		}
		first := rig.requireWaited(t, restarted, seq)
		requireWakes(t, rig.storedWakes(t, resumed), 0)
		rig.acks.redeliverNow(t, first)
		rig.requireAcknowledged(t, restarted, seq, 2)
		if wakes := rig.storedWakes(t, resumed); len(wakes) != 1 {
			t.Errorf("the stream holds %d wake reports for %s, whose message was stored while the durable's listener was stopped, want one", len(wakes), resumed)
		}
		restarted.awaitOutput(t)
		requireOneWakeLine(t, restarted, item, resumed)
		requireWakeAfterOneWait(t, restarted, item)
		if got := aloneReceived(restarted.listenerProcess, item.EventID); got < 1 {
			t.Errorf("control: the restarted listener's handler took the message stored while it was stopped %d times, want at least once", got)
		}
		rig.awaitAcknowledged(t, seq)

		rig.requireNoAnswers(t, restarted, storedBefore)
		if got := rig.acks.of(restarted.durable, freshSeq); !slices.Equal(got, answered) {
			t.Errorf("the durable was answered for deliveries of row b's message, at stream sequence %d, %v, want only the answers before the restart, %v: its listener took again a message the durable had acknowledged", freshSeq, got, answered)
		}
		for _, acknowledged := range []string{staleItem.EventID, freshItem.EventID} {
			if got := aloneReceived(restarted.listenerProcess, acknowledged); got != 0 {
				t.Errorf("the restarted listener took event %s %d times, which its durable had passed already, want never", acknowledged, got)
			}
		}
		if got := countRecords(restarted.listenerProcess, "listener agent wake reported", func(record map[string]any) bool {
			return record["session_id"] == fresh || record["session_id"] == stale
		}); got != 0 {
			t.Errorf("the restarted listener reported %d wakes for messages its durable had passed already, want none", got)
		}
	})
}
