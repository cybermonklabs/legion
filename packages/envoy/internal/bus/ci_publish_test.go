package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/topology"
)

// ciTestEnvelope is a completed workflow_job's CI-lane envelope, keyed on a delivery GUID.
var ciTestEnvelope = contracts.Envelope{
	EventID: "event-ci", Source: "github", SourceEventID: "72d3162e-cc78-11e3-81ab-4c9367dc0958",
	Topic: "notifications.ci.example-org.example-repo.workflow_job", DedupeKey: "github.72d3162e-cc78-11e3-81ab-4c9367dc0958",
	IssuedAt: 1, PayloadSummary: "workflow_job completed", TraceID: "trace-ci",
}

// ciCountedClient is countedClient with the CI events stream on the test's server, at one copy,
// with its publisher's off switch on: each send goes where no stream captures it, so it draws
// "no response from stream" while topology.CIEventsStream is there and captures the publish's subject, as
// a stream whose leader does not serve yet answers.
func ciCountedClient(t *testing.T, options ...ConnectOption) (*Client, *countedPublisher) {
	t.Helper()
	client, counted := countedClient(t, options...)
	for _, store := range topology.Declared() {
		if store.Name() == topology.CIEventsStream {
			config := store.Config()
			config.Replicas, config.MaxBytes = 1, 1<<20
			if _, err := client.JS().AddStream(&config); err != nil {
				t.Fatalf("make %s: %v", topology.CIEventsStream, err)
			}
		}
	}
	counted.off.Store(true)
	return client, counted
}

// A CI publish the server answers "no response from stream" while topology.CIEventsStream is there and
// captures its subject, as during a leader change of that stream, is sent again and stored: here
// the first send draws that answer and the publisher then sends to the publish's own subject.
func TestACIPublishNoStreamTookDuringALeaderChangeIsSentAgainAndStored(t *testing.T) {
	t.Parallel()
	client, counted := ciCountedClient(t, WithPublishAcknowledgementClock(movedAtTheGiveUp(t, clocktest.New(time.Now()))))
	counted.after = func(n int, err error) {
		if n == 1 && errors.Is(err, nats.ErrNoStreamResponse) {
			counted.off.Store(false)
		}
	}
	ack, err := client.PublishCI(rowWait(t), ciTestEnvelope)
	sent := counted.messages()
	if err != nil {
		t.Fatalf("a CI publish no stream took, then sent to its own subject = %v (messages a send %v)", err, sent)
	}
	if ack.Sequence == 0 || ack.Duplicate || len(sent) < 2 {
		t.Fatalf("the publish was acknowledged %+v after %d sends, want a new message stored by a send after the first", ack, len(sent))
	}
}

// A CI publish that no stream takes however often it is sent ends within ciPublishBound, well
// inside the 10 s GitHub waits for a delivery's answer, with "no response from stream" and without
// ErrUnacknowledged, after a few sends.
func TestACIPublishNoStreamTakesEndsWithinItsBound(t *testing.T) {
	t.Parallel()
	client, counted := ciCountedClient(t)
	began := time.Now()
	_, err := client.PublishCI(context.Background(), ciTestEnvelope)
	took, sent := time.Since(began), counted.messages()
	if !errors.Is(err, nats.ErrNoStreamResponse) || errors.Is(err, ErrUnacknowledged) {
		t.Fatalf("a CI publish no stream takes = %v, want nats.ErrNoStreamResponse without ErrUnacknowledged", err)
	}
	if took > ciPublishBound+500*time.Millisecond || len(sent) < 2 || len(sent) > 5 {
		t.Fatalf("the publish took %s and %d sends, want at most %s and two to five sends", took, len(sent), ciPublishBound)
	}
}

// A CI envelope whose payload alone is past the connected server's max payload is refused as too
// large by the payload's own check, which names the payload's size where the check of the encoded
// envelope names the envelope's; the route then stores its marker, as it does for any envelope too
// large to publish whole.
func TestACIPublishWhosePayloadIsPastTheMaxPayloadIsRefusedByItsPayloadCheck(t *testing.T) {
	t.Parallel()
	client, _ := ciCountedClient(t)
	item := ciTestEnvelope
	item.Payload = strings.Repeat("x", int(client.Connection().MaxPayload())+1)
	_, err := client.PublishCI(context.Background(), item)
	if !errors.Is(err, ErrTooLarge) || !strings.Contains(err.Error(), fmt.Sprintf("a payload of %d bytes", len(item.Payload))) {
		t.Fatalf("a CI publish of a %d-byte payload = %v, want ErrTooLarge naming the payload's size", len(item.Payload), err)
	}
}
