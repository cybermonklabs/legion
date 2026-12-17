package bus

import (
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// LEGION-271. A Dispatch publish carries a JetStream MsgId built from the envelope's dedupe key,
// so the stream recognises a repeat of a key it already holds: it stores nothing new, and the
// publish still reaches the agent's subject. Publish throws that verdict away, which is why
// Dispatch cannot tell a retry the stream already held from one it stored.
// PublishReportingDuplicate returns it. Publish itself keeps its signature: it is an interface
// method in cistore, outbox and webhook.
func TestPublishReportingDuplicateReportsTheStreamsVerdict(t *testing.T) {
	t.Parallel()
	client, err := ConnectOwningStream([]string{testnats.URL(t)})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)

	envelope := func(eventID string) contracts.Envelope {
		return contracts.Envelope{
			EventID:        eventID,
			Source:         "dispatch",
			Topic:          "notifications.agent.ses_dup",
			DedupeKey:      "agent.ses_dup.message-1:steer",
			IssuedAt:       contracts.NowMillis(),
			PayloadSummary: "a retried targeted message",
			TraceID:        "trace-" + eventID,
		}
	}

	duplicate, err := client.PublishReportingDuplicate(envelope("first"))
	if err != nil {
		t.Fatalf("first publish: %v", err)
	}
	if duplicate {
		t.Fatalf("first publish reported a duplicate; the stream held nothing")
	}

	duplicate, err = client.PublishReportingDuplicate(envelope("second"))
	if err != nil {
		t.Fatalf("second publish: %v", err)
	}
	if !duplicate {
		t.Fatalf("a repeat of a dedupe key the stream already holds must report a duplicate")
	}

	// The control that keeps the first assertion honest: a different key is not a duplicate,
	// so "duplicate" is not simply what the second publish always answers.
	other := envelope("third")
	other.DedupeKey = "agent.ses_dup.message-1:btw"
	duplicate, err = client.PublishReportingDuplicate(other)
	if err != nil {
		t.Fatalf("third publish: %v", err)
	}
	if duplicate {
		t.Fatalf("a different dedupe key must not report a duplicate")
	}

	// A caller-chosen key can name distinct events, so their own event ids name the stored
	// envelopes (envelopeMsgID). Different event ids under one key are not duplicates; a second
	// send of the same envelope is.
	agent := envelope("fourth")
	agent.Source = "agent"
	agent.Topic = "notifications.agent.ses_dup"
	another := agent
	another.EventID = "fifth"
	for _, publish := range []struct {
		what      string
		item      contracts.Envelope
		duplicate bool
	}{
		{"an agent-sourced publish", agent, false},
		{"another envelope under the same key its caller chose", another, false},
		{"a repeat of the first envelope", agent, true},
	} {
		duplicate, err = client.PublishReportingDuplicate(publish.item)
		if err != nil {
			t.Fatalf("%s: %v", publish.what, err)
		}
		if duplicate != publish.duplicate {
			t.Fatalf("%s reported duplicate %t, want %t", publish.what, duplicate, publish.duplicate)
		}
	}
}

// A delivery exception's dedupe key names the delivery it reports, so it publishes under a MsgId
// and a repeat of it, from a redelivery that ended the same way, is stored once. An exception
// under another key, or one that is not the listener's, carries none.
func TestADeliveryExceptionPublishesUnderAMsgIdOfItsKey(t *testing.T) {
	t.Parallel()
	client, err := ConnectOwningStream([]string{testnats.URL(t)})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)

	exception := func(eventID, dedupeKey string) contracts.Envelope {
		return contracts.Envelope{
			EventID:        eventID,
			Source:         "envoy",
			Topic:          ExceptionTopicPrefix + "notifications.agent.ses_dup",
			DedupeKey:      dedupeKey,
			IssuedAt:       contracts.NowMillis(),
			PayloadSummary: "delivery exception: no_holder",
			TraceID:        "trace-" + eventID,
		}
	}
	publish := func(item contracts.Envelope) bool {
		t.Helper()
		duplicate, err := client.PublishReportingDuplicate(item)
		if err != nil {
			t.Fatalf("publish %s: %v", item.DedupeKey, err)
		}
		return duplicate
	}

	const id = "0123456789abcdef0123456789abcdef"
	if publish(exception(id, DeliveryExceptionDedupePrefix+id)) {
		t.Fatal("the first exception reported a duplicate; the stream held nothing")
	}
	if !publish(exception(id, DeliveryExceptionDedupePrefix+id)) {
		t.Fatal("a repeat of a delivery exception must be a duplicate the stream already holds")
	}

	other := exception("other", "other.key")
	if publish(other) || publish(other) {
		t.Fatal("an exception under a key that is not a delivery exception's carries no MsgId")
	}
	notListeners := exception("agent-made", DeliveryExceptionDedupePrefix+"agent-made")
	notListeners.Source = "agent"
	if publish(notListeners) || publish(notListeners) {
		t.Fatal("an envelope the listener did not make carries no MsgId")
	}
}

// PublishRetained stores a payload that is not an envelope on a subject the stream captures, keeps
// one copy of every publish under one MsgId, and refuses a subject the stream does not capture
// rather than waiting out an acknowledgement JetStream never sends.
func TestPublishRetainedKeepsOneCopyPerMsgID(t *testing.T) {
	t.Parallel()
	client, err := ConnectOwningStream([]string{testnats.URL(t)})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	const subject = "notifications.legion.infra.agents.ses_handoff"

	// The duplicate's acknowledgement names the copy the stream already holds, by its sequence.
	var first uint64
	for i, want := range []bool{false, true} {
		ack, err := client.PublishRetained(ctx, subject, []byte(`{"copy":`+strconv.Itoa(i)+`}`), "handoff.key-1")
		if err != nil {
			t.Fatalf("publish %d: %v", i, err)
		}
		if ack.Duplicate != want {
			t.Fatalf("publish %d duplicate = %t, want %t", i, ack.Duplicate, want)
		}
		switch {
		case ack.Sequence == 0:
			t.Fatalf("publish %d sequence = 0, want the sequence the stream holds its copy at", i)
		case i == 0:
			first = ack.Sequence
		case ack.Sequence != first:
			t.Fatalf("publish %d sequence = %d, want %d, the sequence of the copy the stream holds", i, ack.Sequence, first)
		}
	}
	if ack, err := client.PublishRetained(ctx, subject, []byte(`{"copy":2}`), "handoff.key-2"); err != nil || ack.Duplicate {
		t.Fatalf("another MsgId = %+v, %v; want stored", ack, err)
	}
	info, err := client.JS().StreamInfo(Stream, &nats.StreamInfoRequest{SubjectsFilter: subject})
	if err != nil {
		t.Fatalf("stream info: %v", err)
	}
	if got := info.State.Subjects[subject]; got != 2 {
		t.Fatalf("the stream holds %d messages on %s, want 2", got, subject)
	}
	stored, err := client.JS().GetMsg(Stream, info.State.FirstSeq)
	if err != nil {
		t.Fatalf("read the first stored copy: %v", err)
	}
	if string(stored.Data) != `{"copy":0}` {
		t.Fatalf("stored %s, want the first copy", stored.Data)
	}

	// A role topic is live delivery the listener's role lane owns, and no stream subject captures
	// it (streamSubjects).
	if _, err := client.PublishRetained(ctx, "notifications.role.legion-infra-infra-204-tester", []byte(`{}`), ""); err == nil ||
		!strings.Contains(err.Error(), "does not capture") {
		t.Fatalf("a subject the stream does not capture = %v, want refused", err)
	}
}
