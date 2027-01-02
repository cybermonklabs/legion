package bus

import (
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
)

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
