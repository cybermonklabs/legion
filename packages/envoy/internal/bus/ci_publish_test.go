package bus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/topology"
)

var ciTestEnvelope = contracts.Envelope{
	EventID: "event-ci", Source: "github", SourceEventID: "72d3162e-cc78-11e3-81ab-4c9367dc0958",
	Topic: "notifications.ci.example-org.example-repo.workflow_job", DedupeKey: "github.72d3162e-cc78-11e3-81ab-4c9367dc0958",
	IssuedAt: 1, PayloadSummary: "workflow_job completed", TraceID: "trace-ci",
}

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

func TestACIPublishNoStreamTookDuringALeaderChangeIsSentAgainAndStored(t *testing.T) {
	t.Parallel()
	client, counted := ciCountedClient(t, acknowledgementsUntilTheGiveUp(t))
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

// If this test fails because it is brittle, delete it.
func TestACIPublishNoStreamTakesEndsWithinItsBound(t *testing.T) {
	t.Parallel()
	acknowledgements := clocktest.New(time.Now())
	bound := acknowledgements.Now().Add(ciPublishBound)
	client, counted := ciCountedClient(t, WithPublishAcknowledgementClock(movedAtTheGiveUp(t, acknowledgements)))
	var armed []time.Time
	counted.after = func(n int, _ error) {
		if n == 1 {
			armed = acknowledgements.Armed()
		}
	}
	// The bound passes at the stream read after the second send, once the publish holds that send's
	// answer: a move within the send could end its request before the answer is taken.
	counted.read = func(sent int) {
		if sent == 2 {
			acknowledgements.Set(bound)
		}
	}
	// The stream read waits for its answer rather than its first read limit, whose miss would send
	// a third time.
	ctx := context.WithValue(rowWait(t), firstReadLimitKey{}, time.Hour)
	_, err := client.PublishCI(ctx, ciTestEnvelope)
	sent := counted.messages()
	if !errors.Is(err, nats.ErrNoStreamResponse) || errors.Is(err, ErrUnacknowledged) {
		t.Fatalf("a CI publish no stream takes = %v, want nats.ErrNoStreamResponse without ErrUnacknowledged", err)
	}
	if !slices.Contains(armed, bound) {
		t.Fatalf("the publish's first send went out with %v armed on the acknowledgement clock, want its bound at %s, ciPublishBound (%s) after the publish began", armed, bound, ciPublishBound)
	}
	if len(sent) != 2 {
		t.Fatalf("the publish made %d sends, want 2: its bound passed after the second", len(sent))
	}
}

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
