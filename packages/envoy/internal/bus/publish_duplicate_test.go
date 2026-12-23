package bus

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestPublishReportingDuplicateReportsTheStreamsVerdict(t *testing.T) {
	t.Parallel()
	heldClock := movedAtTheGiveUp(t, clocktest.New(time.Now()))
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, answered(t, WithClock(heldClock), WithPublishAcknowledgementClock(heldClock))...)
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

	other := envelope("third")
	other.DedupeKey = "agent.ses_dup.message-1:btw"
	duplicate, err = client.PublishReportingDuplicate(other)
	if err != nil {
		t.Fatalf("third publish: %v", err)
	}
	if duplicate {
		t.Fatalf("a different dedupe key must not report a duplicate")
	}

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

func TestPublishRetainedKeepsOneCopyPerMsgID(t *testing.T) {
	t.Parallel()
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, answered(t, acknowledgementsUntilTheGiveUp(t))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	const subject = "notifications.legion.infra.agents.ses_handoff"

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

	if _, err := client.PublishRetained(ctx, "notifications.role.legion-infra-infra-204-tester", []byte(`{}`), ""); err == nil ||
		!strings.Contains(err.Error(), "does not capture") {
		t.Fatalf("a subject the stream does not capture = %v, want refused", err)
	}
}
