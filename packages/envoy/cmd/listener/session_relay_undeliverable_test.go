package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The relay's half of a session's strict order: a client that gives up on a frame its host
// refused past the client's bound answers it undeliverable, then done (onReply). The relay stores
// one dead letter on the agent subject of the session that sent the message, acks the message only
// once that letter is stored, and writes one line and one count of what it did.
const (
	undeliverableLine   = "session relay marked a message undeliverable"
	undeliverableSeries = "test_relay_undeliverable"
	// undeliverableWord is the reply a client of this build sends; written out here so a row reads
	// the wire as a client writes it.
	undeliverableWord = "undeliverable"
)

// undeliverableCount is the harness's envoy_relay_undeliverable_total for result, 0 for no series.
func undeliverableCount(t *testing.T, rig *relayRig, result string) int64 {
	t.Helper()
	return max(counterValue(t, metricsBody(t, rig.harness), undeliverableSeries+`{result="`+result+`"}`), 0)
}

// undeliverableKey is the message id and dedupe key of the dead letter for the message stored at
// seq on the stream streamID, which recipient's client answered undeliverable.
func undeliverableKey(recipient, streamID string, seq uint64) string {
	return "envoy.undeliverable." + recipient + "." + streamID + "." + strconv.FormatUint(seq, 10)
}

// storedLetter is a message from Envoy the stream holds on an agent subject, with its envelope.
type storedLetter struct {
	bus.StoredMessage
	item contracts.Envelope
}

// envoyLetters is every message from Envoy the stream holds on any session's agent subject, in
// stream order.
func envoyLetters(t *testing.T, rig *relayRig) []storedLetter {
	t.Helper()
	stored, err := readStored(testwait.Context(t), rig.harness.client, contracts.AgentTopicPrefix+">")
	if err != nil {
		t.Fatalf("read the agent subjects: %v", err)
	}
	var letters []storedLetter
	for _, message := range stored {
		letter := storedLetter{StoredMessage: message}
		if err := json.Unmarshal(message.Data, &letter.item); err != nil {
			t.Fatalf("decode the message at %d on %s: %v", message.Sequence, message.Subject, err)
		}
		if letter.item.Source == "envoy" {
			letters = append(letters, letter)
		}
	}
	return letters
}

// countEnvoyLetters is how many messages from Envoy the stream holds on agent subjects, or -1 when
// the read fails: for an acker's probe, which runs off the test's goroutine.
func countEnvoyLetters(rig *relayRig) int {
	stored, err := readStored(context.Background(), rig.harness.client, contracts.AgentTopicPrefix+">")
	if err != nil {
		return -1
	}
	count := 0
	for _, message := range stored {
		var item contracts.Envelope
		if json.Unmarshal(message.Data, &item) == nil && item.Source == "envoy" {
			count++
		}
	}
	return count
}

// ackProbe is a frame's acker that runs onAck before each acknowledgement it passes on.
type ackProbe struct {
	bus.SessionAcker
	onAck func()
}

func (a ackProbe) Ack() error {
	a.onAck()
	return a.SessionAcker.Ack()
}

// startUndeliverableRecipient registers a session in consumer mode on rig, with the delivery modes
// a send to it needs (deliveryModes) and a stand-in that answers nothing by itself.
func startUndeliverableRecipient(t *testing.T, rig *relayRig, prefix string, topics ...string) (string, *sessionStandIn) {
	t.Helper()
	sessionID := prefix + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.register(t, sessionID, deliveryModes(map[string]any{
		"topics":   append([]string{}, topics...),
		"delivery": map[string]any{"consumer": true, "epoch": "epoch-1"},
	}))
	return sessionID, standIn
}

// sendDirect sends a message from sender to recipient through the rig's own send route, as a
// session's plugin sends one, and returns the event id the route answered.
func sendDirect(t *testing.T, rig *relayRig, sender, recipient string) string {
	t.Helper()
	answer := sendThroughRoutes(t, rig.mux, recipient, map[string]any{"source_session": sender, "message": "a message its recipient refuses"})
	if answer.status != 200 || answer.EventID == "" {
		t.Fatalf("the send from %s to %s answered %d %s, want 200 with an event id", sender, recipient, answer.status, answer.raw)
	}
	return answer.EventID
}

// answerUndeliverable answers frame as a client of this build answers a frame it gave up on: its
// receipt, the refusal that came first, the refusal summary of the episode, undeliverable, done.
func answerUndeliverable(standIn *sessionStandIn, frame relayedFrame) {
	standIn.reply(frame, relayReplyReceived)
	standIn.reply(frame, "refused:busy")
	standIn.reply(frame, "refusal:undeliverable:30000:29000:5:busy")
	standIn.reply(frame, undeliverableWord)
	standIn.reply(frame, relayReplyDone)
}

// A message one session sent another, which the recipient's client answers undeliverable on each
// of two copies, leaves one dead letter in the stream: on the sender's agent subject and no other,
// from Envoy, naming the message by its event id, under the message id the recipient, the stream
// and the sequence make, so two copies, two runs or two pods store one. The recipient's consumer
// acks the message only once the letter is stored.
//
// The first copy's letter is stored and its publish then held, so its ack waits; a registration
// at a new epoch replaces the run, whose restart at the ack floor sends the message again, and the
// client answers the second copy undeliverable too. Both runs publish, the stream keeps the first
// letter, and each copy's ack comes after it.
func TestRelayUndeliverableStoresOneDeadLetterOnTheSendersAgentSubject(t *testing.T) {
	t.Parallel()
	rig, _ := newRefusalRigUnowned(t, time.Hour)
	var calls atomic.Int32
	firstStored, releaseFirst := make(chan struct{}), make(chan struct{})
	letFirstReturn := sync.OnceFunc(func() { close(releaseFirst) })
	t.Cleanup(letFirstReturn)
	client := rig.harness.client
	rig.relays.cfg.publishDeadLetter = func(ctx context.Context, subject string, item contracts.Envelope, msgID string) error {
		err := client.PublishStoredAs(ctx, subject, item, msgID)
		if calls.Add(1) == 1 {
			close(firstStored)
			<-releaseFirst
		}
		return err
	}
	rig.relays.setOwned(endlessTerm())
	recipient, standIn := startUndeliverableRecipient(t, rig, "ses_undeliverable_to_")
	sender := "ses_undeliverable_from_" + id.New()
	sent := sendDirect(t, rig, sender, recipient)

	var lettersAtAck []int
	var acksMu sync.Mutex
	probe := func(held *relayFrame) {
		held.acker = ackProbe{SessionAcker: held.acker, onAck: func() {
			acksMu.Lock()
			defer acksMu.Unlock()
			lettersAtAck = append(lettersAtAck, countEnvoyLetters(rig))
		}}
	}
	first := standIn.receive(t, 1)[0]
	if first.item.EventID != sent {
		t.Fatalf("the recipient's first frame carries %s, want the message sent, %s", first.item.EventID, sent)
	}
	withHeldRelayFrame(t, rig, first, probe)
	answerUndeliverable(standIn, first)
	testwait.Receive(t, "the first copy's dead letter to be stored", firstStored)

	rig.subscribe(t, consumerRegistration(recipient, "epoch-2"))
	again := standIn.receive(t, 1)[0]
	if again.seq != first.seq || again.item.EventID != sent {
		t.Fatalf("the frame after the new epoch carries %d:%s, want the message at %d again", again.seq, again.item.EventID, first.seq)
	}
	withHeldRelayFrame(t, rig, again, probe)
	answerUndeliverable(standIn, again)
	awaitAcked(t, rig.consumers, recipient, first.seq)
	letFirstReturn()
	awaitLines(t, rig, undeliverableLine, recipient, 2)

	streamID := first.msg.Header.Get(relayHeaderStreamID)
	key := undeliverableKey(recipient, streamID, first.seq)
	letters := envoyLetters(t, rig)
	if len(letters) != 1 {
		t.Fatalf("the stream holds %d messages from Envoy on agent subjects, want 1:\n%+v", len(letters), letters)
	}
	letter := letters[0]
	if letter.Subject != contracts.LegacyAgentSubject(sender) || letter.MsgID != key {
		t.Fatalf("the dead letter is on %s under message id %q, want %s under %q", letter.Subject, letter.MsgID, contracts.LegacyAgentSubject(sender), key)
	}
	if letter.item.EventID != keyedEventID(key) || letter.item.DedupeKey != key || letter.item.SourceEventID != sent || letter.item.SourceSession != "" {
		t.Fatalf("the dead letter is %+v, want event id %s, dedupe key %s, source event %s and no source session", letter.item, keyedEventID(key), key, sent)
	}
	for _, named := range []string{recipient, sent} {
		if !strings.Contains(letter.item.Payload, named) {
			t.Errorf("the dead letter's text does not name %s:\n%s", named, letter.item.Payload)
		}
	}
	if got := calls.Load(); got != 2 {
		t.Errorf("the relays made %d dead-letter publishes, want 2, one for each copy", got)
	}
	acksMu.Lock()
	defer acksMu.Unlock()
	if len(lettersAtAck) == 0 {
		t.Fatal("no copy of the message was acknowledged")
	}
	for i, held := range lettersAtAck {
		if held != 1 {
			t.Errorf("ack %d of the message came with %d dead letters stored, want 1: an ack before the letter is stored loses it", i+1, held)
		}
	}
	if stored := undeliverableCount(t, rig, "stored"); stored != 2 {
		t.Errorf("envoy_relay_undeliverable_total counts %d stored, want 2", stored)
	}
	for _, line := range linesIn(rig.harness.logs.String(), undeliverableLine, map[string]any{"session_id": recipient}) {
		requireRecord(t, line, map[string]any{"relay_machine_id": rig.relays.machineID, "stream_seq": float64(first.seq), "event_id": sent, "source_session": sender, "result": "stored"})
	}
}

// A message no session addressed to the recipient, or that names no session to tell, gets no dead
// letter when the recipient answers it undeliverable, and is acked at once: a message on a topic the
// recipient follows, though a session sent it; a GitHub event; a dead letter from Envoy, which names
// no sending session; and a message from Envoy that names one, so two sessions cannot send each
// other dead letters without end. Each is counted not_addressed.
func TestRelayUndeliverableSendsNoDeadLetterForAMessageNoSessionAddressedToIt(t *testing.T) {
	t.Parallel()
	rig, _ := newRefusalRig(t, time.Hour)
	topic := "notifications.team.undeliverable" + strings.ToLower(id.New())
	recipient, standIn := startUndeliverableRecipient(t, rig, "ses_undeliverable_unaddressed_", topic)
	sender := "ses_undeliverable_peer_" + id.New()
	agent := contracts.LegacyAgentSubject(recipient)

	onTopic := listenerTestEnvelope(topic, "undeliverable-topic-"+id.New())
	onTopic.SourceSession = sender
	github := listenerTestEnvelope(agent, "undeliverable-github-"+id.New())
	github.Source = "github"
	deadLetter := listenerTestEnvelope(agent, "undeliverable-letter-"+id.New())
	deadLetter.Source = "envoy"
	fromEnvoy := listenerTestEnvelope(agent, "undeliverable-envoy-"+id.New())
	fromEnvoy.Source = "envoy"
	fromEnvoy.SourceSession = sender
	cases := []contracts.Envelope{onTopic, github, deadLetter, fromEnvoy}
	for _, item := range cases {
		if _, err := rig.harness.client.JS().Publish(item.Topic, marshalListenerEnvelope(t, item)); err != nil {
			t.Fatalf("store %s on %s: %v", item.EventID, item.Topic, err)
		}
		frame := standIn.receive(t, 1)[0]
		requireFrames(t, []relayedFrame{frame}, item)
		answerUndeliverable(standIn, frame)
		awaitAcked(t, rig.consumers, recipient, frame.seq)
	}
	awaitLines(t, rig, undeliverableLine, recipient, len(cases))

	letters := envoyLetters(t, rig)
	if len(letters) != 2 {
		t.Fatalf("the stream holds %d messages from Envoy on agent subjects, want the 2 the row stored itself:\n%+v", len(letters), letters)
	}
	if got := undeliverableCount(t, rig, "not_addressed"); got != int64(len(cases)) {
		t.Errorf("envoy_relay_undeliverable_total counts %d not_addressed, want %d", got, len(cases))
	}
	if got := undeliverableCount(t, rig, "stored") + undeliverableCount(t, rig, "refused"); got != 0 {
		t.Errorf("envoy_relay_undeliverable_total counts %d stored or refused, want none", got)
	}
}

// A dead-letter publish that fails for a reason that can pass is tried again on the relay's retry
// steps, 1 s and then 2 s, while the run holds the session, and the message's ack wait is kept alive
// with progress meanwhile. The third try stores one letter, and the message is acked once, after it.
// A publish the stream refuses for good is not tried again: the message is acked, and the relay
// logs the refusal at ERROR and counts it refused.
func TestRelayUndeliverableRetriesAFailedPublishAndStoresOneLetter(t *testing.T) {
	t.Parallel()
	t.Run("a publish that fails twice and then passes", func(t *testing.T) {
		t.Parallel()
		rig, fake := newRefusalRigUnowned(t, time.Hour)
		var calls atomic.Int32
		client := rig.harness.client
		rig.relays.cfg.publishDeadLetter = func(ctx context.Context, subject string, item contracts.Envelope, msgID string) error {
			if calls.Add(1) <= 2 {
				return errors.New("the row fails the publish")
			}
			return client.PublishStoredAs(ctx, subject, item, msgID)
		}
		rig.relays.setOwned(endlessTerm())
		recipient, standIn := startUndeliverableRecipient(t, rig, "ses_undeliverable_retry_")
		sender := "ses_undeliverable_retry_from_" + id.New()
		sendDirect(t, rig, sender, recipient)
		frame := standIn.receive(t, 1)[0]
		counts := &forwardCounts{}
		lettersAtAck := atomic.Int32{}
		lettersAtAck.Store(-2)
		withHeldRelayFrame(t, rig, frame, func(held *relayFrame) {
			held.acker = ackProbe{SessionAcker: countingForwarder{SessionAcker: held.acker, counts: counts}, onAck: func() {
				lettersAtAck.Store(int32(countEnvoyLetters(rig)))
			}}
		})
		answerUndeliverable(standIn, frame)

		for _, step := range []time.Duration{relayRetryFirst, 2 * relayRetryFirst} {
			retry := fake.Now().Add(step)
			fake.AwaitArmedAt(t, fmt.Sprintf("the dead letter's retry after %s", step), retry)
			fake.Set(retry)
		}
		awaitAcked(t, rig.consumers, recipient, frame.seq)
		awaitLines(t, rig, undeliverableLine, recipient, 1)

		if got := calls.Load(); got != 3 {
			t.Errorf("the relay made %d dead-letter publishes, want 3", got)
		}
		if letters := envoyLetters(t, rig); len(letters) != 1 {
			t.Errorf("the stream holds %d dead letters, want 1:\n%+v", len(letters), letters)
		}
		if acks, inProgress := counts.acks.Load(), counts.inProgress.Load(); acks != 1 || inProgress < 2 {
			t.Errorf("the message was acked %d times with %d progress answers, want one ack and progress at each failed try", acks, inProgress)
		}
		if held := lettersAtAck.Load(); held != 1 {
			t.Errorf("the ack came with %d dead letters stored, want 1", held)
		}
		if stored := undeliverableCount(t, rig, "stored"); stored != 1 {
			t.Errorf("envoy_relay_undeliverable_total counts %d stored, want 1", stored)
		}
	})
	t.Run("a publish the stream refuses for good", func(t *testing.T) {
		t.Parallel()
		rig, _ := newRefusalRigUnowned(t, time.Hour)
		var calls atomic.Int32
		rig.relays.cfg.publishDeadLetter = func(context.Context, string, contracts.Envelope, string) error {
			calls.Add(1)
			return fmt.Errorf("the row refuses the letter: %w", bus.ErrRefused)
		}
		rig.relays.setOwned(endlessTerm())
		recipient, standIn := startUndeliverableRecipient(t, rig, "ses_undeliverable_refused_")
		sendDirect(t, rig, "ses_undeliverable_refused_from_"+id.New(), recipient)
		frame := standIn.receive(t, 1)[0]
		answerUndeliverable(standIn, frame)
		awaitAcked(t, rig.consumers, recipient, frame.seq)
		lines := awaitLines(t, rig, undeliverableLine, recipient, 1)

		if got := calls.Load(); got != 1 {
			t.Errorf("the relay made %d dead-letter publishes, want 1: a refusal for good is not sent again", got)
		}
		requireRecord(t, lines[0], map[string]any{"level": "ERROR", "result": "refused"})
		if refused := undeliverableCount(t, rig, "refused"); refused != 1 {
			t.Errorf("envoy_relay_undeliverable_total counts %d refused, want 1", refused)
		}
	})
}

// The dead letter of one session's message is published off the reply callback, which carries every
// session's receipts: while session A's publish is held, session B's frames, sent one at a time,
// each once B's done of the frame before it is acked, are each acked within the receipt wait.
func TestRelayUndeliverableStopsNoOtherSession(t *testing.T) {
	t.Parallel()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	entered, release := make(chan struct{}), make(chan struct{})
	t.Cleanup(sync.OnceFunc(func() { close(release) }))
	var once sync.Once
	rig.relays.cfg.publishDeadLetter = func(ctx context.Context, _ string, _ contracts.Envelope, _ string) error {
		once.Do(func() { close(entered) })
		select {
		case <-release:
		case <-ctx.Done():
		}
		return errors.New("the row held the publish")
	}
	rig.relays.setOwned(endlessTerm())
	refusing, refusingStandIn := startUndeliverableRecipient(t, rig, "ses_undeliverable_held_")
	other := "ses_undeliverable_other_" + id.New()
	startSessionStandIn(t, rig.url, other, answerDone)
	rig.subscribe(t, consumerRegistration(other, "epoch-1"))

	sendDirect(t, rig, "ses_undeliverable_held_from_"+id.New(), refusing)
	answerUndeliverable(refusingStandIn, refusingStandIn.receive(t, 1)[0])
	testwait.Receive(t, "session A's dead-letter publish to start", entered)

	for i := range 4 {
		_, seq := rig.storeEvent(t, contracts.LegacyAgentSubject(other))
		stored := time.Now()
		for {
			info, err := rig.consumers.Info(testwait.Context(t), other)
			if err == nil && info.NumAckPending == 0 && info.AckFloor.Stream >= seq {
				break
			}
			if time.Since(stored) > relayReceiptWait {
				t.Fatalf("frame %d of session B (seq %d) was not acked within the receipt wait %s while session A's dead letter was held", i+1, seq, relayReceiptWait)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

// A run that ends before its dead letter is stored leaves the message unacked, counted left: the
// session's next run sends the message again, the client answers that copy undeliverable too, and
// the next run stores the one letter and acks the message. Here the first run's publish waits until
// the run's context ends, which a registration at a new epoch brings.
func TestRelayUndeliverableLeavesTheMessageToTheNextRunWhenItsRunEnds(t *testing.T) {
	t.Parallel()
	rig, _ := newRefusalRigUnowned(t, time.Hour)
	entered := make(chan struct{})
	var calls atomic.Int32
	client := rig.harness.client
	rig.relays.cfg.publishDeadLetter = func(ctx context.Context, subject string, item contracts.Envelope, msgID string) error {
		if calls.Add(1) == 1 {
			close(entered)
			<-ctx.Done()
			return ctx.Err()
		}
		return client.PublishStoredAs(ctx, subject, item, msgID)
	}
	rig.relays.setOwned(endlessTerm())
	recipient, standIn := startUndeliverableRecipient(t, rig, "ses_undeliverable_left_")
	sent := sendDirect(t, rig, "ses_undeliverable_left_from_"+id.New(), recipient)
	first := standIn.receive(t, 1)[0]
	counts := &forwardCounts{}
	withHeldRelayFrame(t, rig, first, func(held *relayFrame) {
		held.acker = countingForwarder{SessionAcker: held.acker, counts: counts}
	})
	answerUndeliverable(standIn, first)
	testwait.Receive(t, "the first run's dead-letter publish to start", entered)

	rig.subscribe(t, consumerRegistration(recipient, "epoch-2"))
	again := standIn.receive(t, 1)[0]
	if again.seq != first.seq || again.item.EventID != sent {
		t.Fatalf("the frame after the new epoch carries %d:%s, want the message at %d again", again.seq, again.item.EventID, first.seq)
	}
	answerUndeliverable(standIn, again)
	awaitAcked(t, rig.consumers, recipient, first.seq)
	lines := awaitLines(t, rig, undeliverableLine, recipient, 2)

	results := map[any]int{}
	for _, line := range lines {
		results[line["result"]]++
	}
	if len(lines) != 2 || results["left"] != 1 || results["stored"] != 1 {
		t.Fatalf("the undeliverable lines name results %v, want one left and one stored:\n%v", results, lines)
	}
	if acks := counts.acks.Load(); acks != 0 {
		t.Errorf("the first run acked the message %d times, want none: its run ended before the letter was stored", acks)
	}
	if left, stored := undeliverableCount(t, rig, "left"), undeliverableCount(t, rig, "stored"); left != 1 || stored != 1 {
		t.Errorf("envoy_relay_undeliverable_total counts %d left and %d stored, want one each", left, stored)
	}
	if letters := envoyLetters(t, rig); len(letters) != 1 {
		t.Errorf("the stream holds %d dead letters, want 1:\n%+v", len(letters), letters)
	}
}

// Each pair of a client build and this relay acks the message once. A client of the previous build
// sends done and no undeliverable: the relay acks on that done and stores no dead letter. A client
// of this build sends undeliverable and then done: the relay acks once, on the undeliverable, and
// passes over the done that follows it. An edge listener's relay socket forwards undeliverable and a
// summary whose end is undeliverable to the owning relay, an edge relay, which stores the dead
// letter of a message a session sent through the delivery configuration main.go gives every
// listener.
func TestRelayUndeliverableVersions(t *testing.T) {
	t.Parallel()
	t.Run("a client of the previous build", func(t *testing.T) {
		t.Parallel()
		rig, _ := newRefusalRig(t, time.Hour)
		sessionID, standIn := startRefusalSession(t, rig, "ses_undeliverable_previous_client_")
		_, seq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
		frame := standIn.receive(t, 1)[0]
		counts := &forwardCounts{}
		withHeldRelayFrame(t, rig, frame, func(held *relayFrame) {
			held.acker = countingForwarder{SessionAcker: held.acker, counts: counts}
		})
		standIn.reply(frame, relayReplyReceived)
		standIn.reply(frame, "refused:busy")
		standIn.reply(frame, relayReplyDone)
		awaitAcked(t, rig.consumers, sessionID, seq)
		marker := rig.noneThroughMarker(t, standIn, sessionID)
		standIn.reply(marker, relayReplyDone)
		awaitAcked(t, rig.consumers, sessionID, marker.seq)

		if acks := counts.acks.Load(); acks != 1 {
			t.Errorf("the relay acked the message %d times, want 1", acks)
		}
		if lines := linesIn(rig.harness.logs.String(), undeliverableLine, nil); len(lines) != 0 {
			t.Errorf("the relay wrote %v for a client that sent no undeliverable, want nothing", lines)
		}
	})
	t.Run("a client of this build", func(t *testing.T) {
		t.Parallel()
		rig, _ := newRefusalRig(t, time.Hour)
		sessionID, standIn := startRefusalSession(t, rig, "ses_undeliverable_this_client_")
		_, seq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
		frame := standIn.receive(t, 1)[0]
		counts := &forwardCounts{}
		withHeldRelayFrame(t, rig, frame, func(held *relayFrame) {
			held.acker = countingForwarder{SessionAcker: held.acker, counts: counts}
		})
		answerUndeliverable(standIn, frame)
		awaitAcked(t, rig.consumers, sessionID, seq)
		awaitLines(t, rig, undeliverableLine, sessionID, 1)
		// The relay hears one connection's replies in order, so by the marker's ack the done after
		// undeliverable has been heard.
		marker := rig.noneThroughMarker(t, standIn, sessionID)
		standIn.reply(marker, relayReplyDone)
		awaitAcked(t, rig.consumers, sessionID, marker.seq)

		if acks, naks := counts.acks.Load(), counts.naks.Load(); acks != 1 || naks != 0 {
			t.Errorf("the relay acked the message %d times and naked it %d times, want one ack", acks, naks)
		}
	})
	t.Run("an edge relay socket", func(t *testing.T) {
		t.Parallel()
		for _, body := range []string{undeliverableWord, "refusal:undeliverable:30000:29000:5:busy"} {
			if !relayReceiptBody([]byte(body)) {
				t.Errorf("the relay socket refuses %q, want it forwarded", body)
			}
		}
		rig := newRelaySocketRig(t)
		const session = "ses_edge_undeliverable"
		rig.owner.subscribe(t, consumerRegistration(session, "epoch-1"))
		client, _ := rig.open(t, session)
		client.subscribeOwn(session)
		sender := "ses_edge_undeliverable_sender"
		sent := listenerTestEnvelope(contracts.LegacyAgentSubject(session), "edge-undeliverable-"+id.New())
		sent.SourceSession = sender
		ack, err := rig.owner.harness.client.JS().Publish(sent.Topic, marshalListenerEnvelope(t, sent))
		if err != nil {
			t.Fatalf("store the message to %s: %v", session, err)
		}
		seq := ack.Sequence
		frame := client.next(5 * time.Second)
		if frame.Op != "msg" {
			t.Fatalf("the socket sent %s, want a msg", frame.raw)
		}
		client.pub(frame.Reply, relayReplyReceived)
		client.pub(frame.Reply, "refusal:undeliverable:30000:29000:5:busy")
		client.pub(frame.Reply, undeliverableWord)
		client.pub(frame.Reply, relayReplyDone)
		awaitAcked(t, rig.owner.consumers, session, seq)
		lines := awaitLines(t, rig.owner, undeliverableLine, session, 1)
		requireRecord(t, lines[0], map[string]any{"result": "stored", "source_session": sender, "event_id": sent.EventID})
		if letters := envoyLetters(t, rig.owner); len(letters) != 1 || letters[0].Subject != contracts.LegacyAgentSubject(sender) {
			t.Fatalf("the owner's stream holds dead letters %+v, want one on %s", letters, contracts.LegacyAgentSubject(sender))
		}
		summaries := awaitLines(t, rig.owner, refusalHeardLine, session, 1)
		if len(summaries) != 1 || summaries[0]["end"] != "undeliverable" {
			t.Fatalf("the owner logged the summaries %v, want the one with end undeliverable the socket carried", summaries)
		}
	})
}

// A run that returns on its own, as one whose session's consumer is gone does (restartFailed),
// ends the dead-letter tries of the message its session answered undeliverable, as a run the loop
// stops does: the worker ends with result left and starts no try after the run returned. Its
// first try fails, so the worker waits its retry; the consumer is then deleted under the pull,
// and the relay's own retry finds no consumer and returns.
func TestRelayUndeliverableTriesEndWhenTheRunReturnsOnItsOwn(t *testing.T) {
	t.Parallel()
	rig, fake := newRefusalRigUnowned(t, time.Hour)
	var calls atomic.Int32
	rig.relays.cfg.publishDeadLetter = func(context.Context, string, contracts.Envelope, string) error {
		calls.Add(1)
		return errors.New("the row fails the publish")
	}
	rig.relays.setOwned(endlessTerm())
	recipient, standIn := startUndeliverableRecipient(t, rig, "ses_undeliverable_run_returns_")
	sendDirect(t, rig, "ses_undeliverable_run_returns_from_"+id.New(), recipient)
	answerUndeliverable(standIn, standIn.receive(t, 1)[0])
	testwait.Until(t, "the first dead-letter publish to fail", func() (int32, bool) {
		return calls.Load(), calls.Load() == 1
	})
	firstRetry := fake.Now().Add(relayRetryFirst)
	fake.AwaitArmedAt(t, "the dead letter's retry", firstRetry)

	name, ok := bus.SessionConsumerName(recipient)
	if !ok {
		t.Fatalf("no consumer name for %s", recipient)
	}
	if err := rig.harness.client.JS().DeleteConsumer(bus.Stream, name); err != nil {
		t.Fatalf("delete the consumer of %s under its pull: %v", recipient, err)
	}
	awaitLines(t, rig, "session relay pull ended; restarting at the ack floor", recipient, 1)
	// The relay's retry of its pull runs on the fake clock too; the clock moves a retry step at a
	// time until the relay finds no consumer and pauses, whatever timer it arms on the way.
	testwait.Until(t, "the relay to find no consumer and pause", func() (int, bool) {
		paused := len(linesIn(rig.harness.logs.String(), "session relay paused: the session has no consumer; its next registration creates one", map[string]any{"session_id": recipient}))
		if paused == 0 {
			fake.Advance(relayRetryFirst)
		}
		return paused, paused > 0
	})
	if !rig.relays.runs.wait(testwait.Context(t)) {
		t.Fatal("the relay did not return once it found no consumer")
	}
	bounded, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if !rig.relays.undeliverables.wait(bounded) {
		t.Fatalf("the dead-letter worker still runs 10 s after its run returned, %d tries made", calls.Load())
	}
	tries := calls.Load()
	fake.Advance(relayRetryMax)
	if got := calls.Load(); got != tries {
		t.Fatalf("the dead-letter publishes went from %d to %d after the run returned, want none", tries, got)
	}
	if left := undeliverableCount(t, rig, "left"); left != 1 {
		t.Fatalf("envoy_relay_undeliverable_total counts %d left, want 1", left)
	}
}

// A pod past its receive term starts no dead-letter publish, though its run has not been cancelled
// yet: each try starts under the term (termContext), as every act a relay starts on its own does,
// and with none current the result is left and the message is not acked, for the next pod. The
// control is a live term, under which the one try starts and the message is acked.
func TestRelayUndeliverableStartsNoPublishPastItsTerm(t *testing.T) {
	t.Parallel()
	for _, pastTerm := range []bool{false, true} {
		name := "a live term"
		if pastTerm {
			name = "a term past its loss deadline"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, logs := newUnitRelays(clocktest.New(time.Unix(0, 0)))
			left := time.Hour
			if pastTerm {
				left = -time.Nanosecond
			}
			m.term = &relayTerm{ctx: context.Background(), untilLoss: func() time.Duration { return left }}
			run := &relayRun{sessionID: "ses_undeliverable_term", startID: 1, ctx: context.Background()}
			item := listenerTestEnvelope(contracts.LegacyAgentSubject(run.sessionID), "undeliverable-term-"+id.New())
			item.SourceSession = "ses_undeliverable_term_from"
			acker := heldUnitFrameOf(m, run, "TOKENOFTHETERMFENCEDFRAME007", "stream-1", 7, 1, marshalListenerEnvelope(t, item))
			m.frames["TOKENOFTHETERMFENCEDFRAME007"].subject = item.Topic
			var calls atomic.Int32
			m.cfg.publishDeadLetter = func(ctx context.Context, _ string, _ contracts.Envelope, _ string) error {
				calls.Add(1)
				return ctx.Err()
			}
			replyUnit(m, run.sessionID, "TOKENOFTHETERMFENCEDFRAME007", relayReplyUndeliverable)
			if !m.undeliverables.wait(testwait.Context(t)) {
				t.Fatal("the undeliverable message's worker did not end")
			}

			wantCalls, wantAcks, wantResult := int32(1), int32(1), "stored"
			if pastTerm {
				wantCalls, wantAcks, wantResult = 0, 0, "left"
			}
			if got := calls.Load(); got != wantCalls {
				t.Fatalf("the relay started %d dead-letter publishes, want %d", got, wantCalls)
			}
			if got := acker.acks.Load(); got != wantAcks {
				t.Fatalf("the message was acked %d times, want %d", got, wantAcks)
			}
			lines := linesIn(logs.String(), undeliverableLine, nil)
			if len(lines) != 1 || lines[0]["result"] != wantResult {
				t.Fatalf("the undeliverable lines are %v, want one with result %s", lines, wantResult)
			}
		})
	}
}

// The listener's stop waits for the dead-letter work of a message its session answered
// undeliverable: the stop cancels the run, which ends the work's try, and returns only once the
// work has ended, with result left.
func TestRelayUndeliverableStopWaitsForItsWork(t *testing.T) {
	t.Parallel()
	rig, _ := newRefusalRigUnowned(t, time.Hour)
	entered, cancelled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	t.Cleanup(letGo)
	rig.relays.cfg.publishDeadLetter = func(ctx context.Context, _ string, _ contracts.Envelope, _ string) error {
		close(entered)
		<-ctx.Done()
		close(cancelled)
		<-release
		return ctx.Err()
	}
	rig.relays.setOwned(endlessTerm())
	recipient, standIn := startUndeliverableRecipient(t, rig, "ses_undeliverable_stop_")
	sendDirect(t, rig, "ses_undeliverable_stop_from_"+id.New(), recipient)
	answerUndeliverable(standIn, standIn.receive(t, 1)[0])
	testwait.Receive(t, "the dead-letter publish to start", entered)

	stopped := make(chan struct{})
	go func() {
		rig.relays.stop(testwait.Context(t))
		close(stopped)
	}()
	testwait.Receive(t, "the stop to cancel the dead-letter publish", cancelled)
	select {
	case <-stopped:
		t.Fatal("the stop returned while the dead-letter work was held")
	case <-time.After(50 * time.Millisecond):
	}
	letGo()
	testwait.Receive(t, "the stop to return once the dead-letter work ended", stopped)
	if left := undeliverableCount(t, rig, "left"); left != 1 {
		t.Fatalf("envoy_relay_undeliverable_total counts %d left, want 1", left)
	}
}

// The dead letter says why Envoy did not deliver the message, by what the relay heard on its frame:
// a refusal's class, or a refusal summary whose end is undeliverable, means the session refused it
// for longer than Envoy waits; a frame given up with no refusal heard came after a later message
// of the session, which the session took first, and the letter says that instead.
func TestTheDeadLetterSaysWhyByWhatTheRelayHeard(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		heard   []string
		refused bool
	}{
		{name: "a refusal's class", heard: []string{"refused:busy"}, refused: true},
		{name: "a summary ending undeliverable", heard: []string{"refusal:undeliverable:30000:29000:5:busy"}, refused: true},
		{name: "no refusal: a frame that came after a later one", refused: false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m, _ := newUnitRelays(clocktest.New(time.Unix(0, 0)))
			run := &relayRun{sessionID: "ses_dead_letter_text", startID: 1, ctx: context.Background()}
			item := listenerTestEnvelope(contracts.LegacyAgentSubject(run.sessionID), "dead-letter-text-"+id.New())
			item.SourceSession = "ses_dead_letter_text_from"
			const token = "TOKENOFTHEDEADLETTERTEXT0007"
			acker := heldUnitFrameOf(m, run, token, "stream-1", 7, 1, marshalListenerEnvelope(t, item))
			m.frames[token].subject = item.Topic
			var mu sync.Mutex
			var letters []contracts.Envelope
			m.cfg.publishDeadLetter = func(_ context.Context, _ string, letter contracts.Envelope, _ string) error {
				mu.Lock()
				defer mu.Unlock()
				letters = append(letters, letter)
				return nil
			}
			for _, reply := range row.heard {
				replyUnit(m, run.sessionID, token, reply)
			}
			replyUnit(m, run.sessionID, token, relayReplyUndeliverable)
			awaitUndeliverableAcked(t, m, acker)

			mu.Lock()
			defer mu.Unlock()
			if len(letters) != 1 {
				t.Fatalf("the relay published %d dead letters, want 1", len(letters))
			}
			text := letters[0].Payload + "\n" + letters[0].PayloadSummary
			refusedText, laterText := strings.Contains(text, "refused the message"), strings.Contains(text, "after a later message")
			if refusedText != row.refused || laterText == row.refused {
				t.Fatalf("the dead letter says:\n%s\nwant it to say the session refused the message: %v; that it came after a later message: %v", text, row.refused, !row.refused)
			}
		})
	}
}
