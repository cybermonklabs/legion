package bus_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	deniedIssueTopic   = "notifications.dispatch.issue.ACME-7.message.created"
	deniedSessionTopic = "notifications.agent.session-7.mention.created"
)

func streamEnvelope(topic string) contracts.Envelope {
	return contracts.Envelope{
		EventID:       "evt-" + topic,
		Source:        "dispatch",
		SourceEventID: "source-" + topic,
		Topic:         topic,
		DedupeKey:     "dedupe-" + topic,
		IssuedAt:      contracts.NowMillis(),
	}
}

func windowAnswer(t *testing.T, topic string, outcome <-chan error) error {
	t.Helper()
	return testwait.Receive(t, "the answer to the send to "+topic, outcome)
}

//nolint:paralleltest // it calls t.Setenv (NATS_NKEY_SEED, in jetStreamGrantedClient).
func TestAWindowAnswersEachDeniedJetStreamSendItsOwnDenial(t *testing.T) {
	window := jetStreamGrantedClient(t).WindowUntil(nil)
	issue := window.PublishAsync(streamEnvelope(deniedIssueTopic))
	session := window.PublishAsync(streamEnvelope(deniedSessionTopic))

	for _, send := range []struct {
		topic   string
		other   string
		outcome <-chan error
	}{
		{topic: deniedIssueTopic, other: deniedSessionTopic, outcome: issue},
		{topic: deniedSessionTopic, other: deniedIssueTopic, outcome: session},
	} {
		err := windowAnswer(t, send.topic, send.outcome)
		if !errors.Is(err, bus.ErrPublishDenied) || !errors.Is(err, natsgo.ErrPermissionViolation) {
			t.Fatalf("the denied send to %s was answered %v, want ErrPublishDenied wrapping the permissions violation",
				send.topic, err)
		}
		if errors.Is(err, bus.ErrUnavailable) {
			t.Fatalf("the denied send to %s was answered %v, which reads as an unreachable NATS", send.topic, err)
		}
		if !strings.Contains(err.Error(), `Permissions Violation for Publish to "`+send.topic+`"`) {
			t.Fatalf("the denied send to %s was answered %q, which does not carry the server's violation of that subject",
				send.topic, err)
		}
		if strings.Contains(err.Error(), send.other) {
			t.Fatalf("the denied send to %s was answered %q, which names the other send's subject", send.topic, err)
		}
	}

	granted := jetStreamGrantedClient(t, "notifications.dispatch.>", "notifications.agent.>").WindowUntil(nil)
	issue = granted.PublishAsync(streamEnvelope(deniedIssueTopic))
	session = granted.PublishAsync(streamEnvelope(deniedSessionTopic))
	for _, send := range []struct {
		topic   string
		outcome <-chan error
	}{
		{topic: deniedIssueTopic, outcome: issue},
		{topic: deniedSessionTopic, outcome: session},
	} {
		if err := windowAnswer(t, send.topic, send.outcome); err != nil {
			t.Fatalf("the granted send to %s was answered %v, want accepted", send.topic, err)
		}
	}
}

func batchEnvelope(topic, event string) contracts.Envelope {
	item := streamEnvelope(topic)
	item.EventID = "evt-" + event
	item.SourceEventID = "source-" + event
	item.DedupeKey = "dedupe-" + event
	return item
}

//nolint:paralleltest // it calls t.Setenv (NATS_NKEY_SEED, in jetStreamGrantedClient).
func TestAWindowAnswersEachDeniedSendOfOneSubjectItsOwnDenial(t *testing.T) {
	window := jetStreamGrantedClient(t).WindowUntil(nil)
	first := window.PublishAsync(batchEnvelope(deniedIssueTopic, "comment-1"))
	second := window.PublishAsync(batchEnvelope(deniedIssueTopic, "comment-2"))

	for _, send := range []struct {
		event   string
		outcome <-chan error
	}{
		{event: "comment-1", outcome: first},
		{event: "comment-2", outcome: second},
	} {
		err := windowAnswer(t, deniedIssueTopic, send.outcome)
		if !errors.Is(err, bus.ErrPublishDenied) || !errors.Is(err, natsgo.ErrPermissionViolation) {
			t.Fatalf("the denied send of %s was answered %v, want ErrPublishDenied wrapping the permissions violation",
				send.event, err)
		}
		if errors.Is(err, bus.ErrUnavailable) {
			t.Fatalf("the denied send of %s was answered %v, which reads as an unreachable NATS", send.event, err)
		}
		if !strings.Contains(err.Error(), `Permissions Violation for Publish to "`+deniedIssueTopic+`"`) {
			t.Fatalf("the denied send of %s was answered %q, which does not carry the server's violation of that subject",
				send.event, err)
		}
	}

	client := jetStreamGrantedClient(t, "notifications.dispatch.>")
	granted := client.WindowUntil(nil)
	first = granted.PublishAsync(batchEnvelope(deniedIssueTopic, "comment-1"))
	second = granted.PublishAsync(batchEnvelope(deniedIssueTopic, "comment-2"))
	for _, send := range []struct {
		event   string
		outcome <-chan error
	}{
		{event: "comment-1", outcome: first},
		{event: "comment-2", outcome: second},
	} {
		if err := windowAnswer(t, deniedIssueTopic, send.outcome); err != nil {
			t.Fatalf("the granted send of %s was answered %v, want accepted", send.event, err)
		}
	}
	info, err := client.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	if info.State.Msgs != 2 {
		t.Fatalf("the stream holds %d messages of the granted sends, want both", info.State.Msgs)
	}
}

// A frame of a fast batch carries Nats-Batch- headers, so the bus never sends it twice: a refusal of
// its subject stops the batch as uncertain, never denied (INFRA-10477).
//
//nolint:paralleltest // it calls t.Setenv (NATS_NKEY_SEED, in jetStreamGrantedClient).
func TestAFastBatchWhoseSendIsRefusedStopsUncertain(t *testing.T) {
	client := jetStreamGrantedClient(t, "notifications.dispatch.issue.ACME-8.>")
	bustest.SetStreamAllowsBatches(t, client.Conn, true)
	items := make([]contracts.Envelope, 4)
	for i := range 3 {
		items[i] = batchEnvelope("notifications.dispatch.issue.ACME-8.message.created", fmt.Sprint("granted-", i))
	}
	items[3] = batchEnvelope(deniedIssueTopic, "denied")
	outcome := testwait.Receive(t, "the batch whose last send is refused", client.WindowUntil(nil).PublishBatchAsync(t.Context(), bus.AsPublished(items)).Outcome)
	var stopped *bus.BatchStopError
	if !errors.Is(outcome.Err, bus.ErrBatchStopped) || !errors.As(outcome.Err, &stopped) || !errors.Is(stopped.Cause, bus.ErrPublishUncertain) || errors.Is(stopped.Cause, bus.ErrPublishDenied) {
		t.Fatalf("the batch whose last send is refused = %+v, want a stop caused by the uncertain refusal and not a denial", outcome)
	}
}
