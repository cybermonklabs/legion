package bus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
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
	client, counted := ciCountedClient(t)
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

// endedBounds is an acknowledgement clock whose bounds end only when the test ends them, so the
// test, not the machine's load, places a bound's end between two sends.
type endedBounds struct {
	mu    sync.Mutex
	asked []time.Duration
	ends  []context.CancelCauseFunc
}

func (b *endedBounds) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	bounded, end := context.WithCancelCause(ctx)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.asked = append(b.asked, d)
	b.ends = append(b.ends, end)
	return bounded, func() { end(nil) }
}

func (b *endedBounds) end() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, end := range b.ends {
		end(context.DeadlineExceeded)
	}
}

func (b *endedBounds) timeouts() []time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.asked)
}

func TestACIPublishNoStreamTakesEndsWithinItsBound(t *testing.T) {
	t.Parallel()
	bounds := &endedBounds{}
	client, counted := ciCountedClient(t, WithPublishAcknowledgementClock(bounds))
	counted.read = func(sent int) {
		if sent == 2 {
			bounds.end()
		}
	}
	// The stream read after each send waits for its answer: a read cut at its limit would let the
	// next send start before the test ends the bound in that read.
	ctx := context.WithValue(testwait.Context(t), firstReadLimitKey{}, time.Hour)
	_, err := client.PublishCI(ctx, ciTestEnvelope)
	sent := counted.messages()
	if !errors.Is(err, nats.ErrNoStreamResponse) || errors.Is(err, ErrUnacknowledged) {
		t.Fatalf("a CI publish no stream takes = %v, want nats.ErrNoStreamResponse without ErrUnacknowledged", err)
	}
	if asked := bounds.timeouts(); !slices.Contains(asked, ciPublishBound) || len(sent) < 2 || len(sent) > 5 {
		t.Fatalf("the publish asked its acknowledgement clock for %v and made %d sends, want ciPublishBound (%s) among them and two to five sends", asked, len(sent), ciPublishBound)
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
