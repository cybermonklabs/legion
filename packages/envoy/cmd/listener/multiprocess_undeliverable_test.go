//go:build multiprocess

// The undeliverable row of the two-pod suite (multiprocess_harness_test.go): a refusal the
// session's client began while one pod relayed it ends, past the client's bound, on the copy the
// next pod sends.

package main

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
)

// mpScriptedFrame is one frame a scripted session received: the message, its envelope, its stream
// sequence and the relay that sent it (mpRelayOf).
type mpScriptedFrame struct {
	msg   *natsgo.Msg
	item  contracts.Envelope
	seq   uint64
	relay string
}

// mpStartScriptedSession takes sessionID's relay frames on a connection of the row's own and hands
// each to the row unanswered, so the row answers each as the client it plays would. A connection
// probe is answered done at once, as every client answers it.
func mpStartScriptedSession(t *testing.T, uri, sessionID string) (<-chan mpScriptedFrame, func(mpScriptedFrame, ...string)) {
	t.Helper()
	conn, err := natsgo.Connect(uri, natsgo.Name("mp-scripted-"+sessionID))
	if err != nil {
		t.Fatalf("connect %s's scripted session: %v", sessionID, err)
	}
	t.Cleanup(conn.Close)
	frames := make(chan mpScriptedFrame, 64)
	if _, err := conn.Subscribe(bus.DeliverSubject(sessionID), func(msg *natsgo.Msg) {
		if msg.Header.Get(bus.ConnectionProbeHeader) == "1" {
			_ = msg.Respond([]byte(relayReplyDone))
			return
		}
		frame := mpScriptedFrame{msg: msg, relay: mpRelayOf(msg.Reply, sessionID)}
		_ = json.Unmarshal(msg.Data, &frame.item)
		frame.seq, _ = strconv.ParseUint(msg.Header.Get(relayHeaderStreamSeq), 10, 64)
		frames <- frame
	}); err != nil {
		t.Fatalf("subscribe %s's scripted session: %v", sessionID, err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush %s's scripted session: %v", sessionID, err)
	}
	reply := func(frame mpScriptedFrame, words ...string) {
		for _, word := range words {
			if err := conn.Publish(frame.msg.Reply, []byte(word)); err != nil {
				t.Errorf("reply %s to %s: %v", word, frame.item.EventID, err)
			}
		}
		if err := conn.Flush(); err != nil {
			t.Errorf("flush the replies to %s: %v", frame.item.EventID, err)
		}
	}
	return frames, reply
}

// mpNextFrame is the scripted session's next frame, failing the row when none comes within the bound.
func mpNextFrame(t *testing.T, frames <-chan mpScriptedFrame, within time.Duration, what string) mpScriptedFrame {
	t.Helper()
	select {
	case frame := <-frames:
		return frame
	case <-time.After(within):
		t.Fatalf("no frame reached the session within %s: %s", within, what)
		return mpScriptedFrame{}
	}
}

// A refusal that began while pod-a relayed the session ends, past the client's bound, on pod-b's
// copy. The scripted client refuses message N on pod-a's frame as a client of this build does: a
// refused:busy and progress, no nak, since it holds N and gives it to its host again itself. Pod-a
// is stopped; its settle gives N back, and pod-b, which takes the receive term, sends N again. The
// client's bound has passed, so it answers pod-b's copy undeliverable and done. Pod-b stores one
// dead letter on the sender's agent subject, acks N, and the session's next frame is N+1, with no
// further copy of N. N's one refused_message_end event comes from pod-b, end undeliverable, with
// the refusal pod-a heard: pod-a's stop is no end of N, and the machine's refusal ledger carries
// pod-a's history to pod-b.
func TestMultiprocessUndeliverableAcrossHandOver(t *testing.T) {
	// Not parallel: pod-b must take the term within mpHardBound of pod-a's stop.
	uri := mpNATS(t)
	binary := cmdtest.Build(t, "envoy-listener")
	a, b := mpStartPair(t, binary, uri)
	recipient := "ses_mp_undeliverable_to"
	sender := "ses_mp_undeliverable_from"
	frames, reply := mpStartScriptedSession(t, uri, recipient)
	a.subscribe(t, mpNATSRegistration(t, nil, recipient))
	publisher := mpConnectPublisher(t, uri)

	n := contracts.Envelope{
		EventID:        "evt-mp-undeliverable-" + id.New(),
		Source:         "agent",
		SourceSession:  sender,
		SourceEventID:  "mp-undeliverable",
		Topic:          contracts.LegacyAgentSubject(recipient),
		DedupeKey:      "multiprocess.undeliverable." + id.New(),
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: "a message its recipient refuses past the bound",
		TraceID:        id.New(),
	}
	if err := publisher.client.Publish(n); err != nil {
		t.Fatalf("publish N from %s to %s: %v", sender, recipient, err)
	}
	first := mpNextFrame(t, frames, 20*time.Second, "pod-a's frame of N")
	if first.item.EventID != n.EventID {
		t.Fatalf("pod-a's first frame carries %s, want N, %s", first.item.EventID, n.EventID)
	}
	refusing := time.Now().UnixMilli()
	reply(first, relayReplyReceived, "refused:busy", relayReplyProgress)
	mpEventually(t, 10*time.Second, "N to stand unacknowledged on the session's consumer", func() bool {
		return publisher.sessionAckPending(recipient) == 1
	})
	awaitSessionConsumerStored(t, publisher.client.Conn, recipient)

	refused := time.Now().UnixMilli()
	a.Terminate(t)
	a.WaitExit(t, "SIGTERM")
	mpWaitActive(t, b, mpHardBound)
	again := mpNextFrame(t, frames, 30*time.Second, "pod-b's copy of N")
	if again.item.EventID != n.EventID || again.seq != first.seq || again.relay == first.relay {
		t.Fatalf("the frame after the hand-over carries %d:%s from %s, want N at %d from pod-b, not pod-a's %s", again.seq, again.item.EventID, again.relay, first.seq, first.relay)
	}
	reply(again, relayReplyReceived, "refusal:undeliverable:30000:29000:5:busy", "undeliverable", relayReplyDone)

	key := "envoy.undeliverable." + recipient + "." + again.msg.Header.Get(relayHeaderStreamID) + "." + strconv.FormatUint(again.seq, 10)
	var letters []bus.StoredMessage
	mpEventually(t, 15*time.Second, "pod-b to store N's dead letter", func() bool {
		letters = mpEnvoyLetters(t, publisher.client)
		return len(letters) > 0
	})
	mpEventually(t, 10*time.Second, "pod-b to ack N", func() bool {
		return publisher.sessionAckPending(recipient) == 0
	})
	next := publisher.mustPublish(t, recipient)
	after := mpNextFrame(t, frames, 20*time.Second, "N+1")
	if after.item.EventID != next.event {
		t.Fatalf("the session's frame after N's undeliverable carries %d:%s, want N+1, %s", after.seq, after.item.EventID, next.event)
	}
	reply(after, relayReplyReceived, relayReplyDone)

	time.Sleep(mpQuiet)
	select {
	case extra := <-frames:
		t.Fatalf("the session was sent %d:%s after N+1, want nothing more", extra.seq, extra.item.EventID)
	default:
	}
	letters = mpEnvoyLetters(t, publisher.client)
	if len(letters) != 1 {
		t.Fatalf("the stream holds %d messages from Envoy on agent subjects, want N's one dead letter: %+v", len(letters), letters)
	}
	if letters[0].Subject != contracts.LegacyAgentSubject(sender) || letters[0].MsgID != key {
		t.Fatalf("the dead letter is on %s under %q, want %s under %q", letters[0].Subject, letters[0].MsgID, contracts.LegacyAgentSubject(sender), key)
	}
	if lineWith(b.Output.String(), `"msg":"`+undeliverableLine+`"`, `"result":"stored"`) == "" {
		t.Fatalf("%s wrote no line that it stored N's dead letter", b.instance)
	}
	if events := linesIn(a.Output.String(), "refused_message_end", nil); len(events) != 0 {
		t.Fatalf("%s emitted %v as the session left it, want nothing", a.instance, events)
	}
	events := linesIn(b.Output.String(), "refused_message_end", nil)
	if len(events) != 1 {
		t.Fatalf("%s emitted %d refused_message_end records, want N's one:\n%v", b.instance, len(events), events)
	}
	requireRecord(t, events[0], map[string]any{"session_id": recipient, "stream_seq": float64(first.seq), "classes": "busy", "end": "undeliverable"})
	requireRefusalTimes(t, events[0], refusing, refused)
}

// mpEnvoyLetters is every message from Envoy the stream holds on any session's agent subject.
func mpEnvoyLetters(t *testing.T, client *bus.Client) []bus.StoredMessage {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	stored, err := readStored(ctx, client, contracts.AgentTopicPrefix+">")
	if err != nil {
		t.Fatalf("read the agent subjects: %v", err)
	}
	var letters []bus.StoredMessage
	for _, message := range stored {
		var item contracts.Envelope
		if json.Unmarshal(message.Data, &item) == nil && item.Source == "envoy" {
			letters = append(letters, message)
		}
	}
	return letters
}
