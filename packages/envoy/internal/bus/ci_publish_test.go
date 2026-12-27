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

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

var ciTestEnvelope = contracts.Envelope{
	EventID: "event-ci", Source: "github", SourceEventID: "72d3162e-cc78-11e3-81ab-4c9367dc0958",
	Topic: "notifications.ci.example-org.example-repo.workflow_job", DedupeKey: "github.72d3162e-cc78-11e3-81ab-4c9367dc0958",
	IssuedAt: 1, PayloadSummary: "workflow_job completed", TraceID: "trace-ci",
}

func ciCountedClient(t *testing.T) (*Client, *countedPublisher) {
	t.Helper()
	client, counted := countedClient(t)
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

func (b *endedBounds) endCI() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if i := slices.Index(b.asked, ciPublishBound); i >= 0 {
		b.ends[i](context.DeadlineExceeded)
	}
}

func (b *endedBounds) timeouts() []time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.asked)
}

var errAFourthSend = errors.New("the publish began a fourth send after the test ended its CI bound")

func TestACIPublishNoStreamTakesEndsWithinItsBound(t *testing.T) {
	t.Parallel()
	bounds := &endedBounds{}
	pauses := clocktest.New(time.Unix(0, 0))
	pauses.MoveAtEachArm(t)
	client, counted := ciCountedClient(t)
	client.publishAcknowledgementClock = bounds
	ctx, stop := context.WithCancelCause(context.WithValue(context.WithValue(testwait.Context(t), firstReadLimitKey{}, time.Hour), noStreamClockKey{}, pauses))
	defer stop(nil)
	var mu sync.Mutex
	var answered2, began3 time.Time
	fourth := make(chan struct{})
	counted.starting = func(n int) {
		mu.Lock()
		defer mu.Unlock()
		switch n {
		case 3:
			began3 = pauses.Now()
		case 4:
			close(fourth)
			stop(errAFourthSend)
		}
	}
	counted.after = func(n int, _ error) {
		if n == 2 {
			mu.Lock()
			defer mu.Unlock()
			answered2 = pauses.Now()
		}
	}
	counted.read = func(sent int) {
		if sent == 3 {
			bounds.endCI()
		}
	}
	published := make(chan error, 1)
	go func() {
		_, err := client.PublishCI(ctx, ciTestEnvelope)
		published <- err
	}()
	giveUp, bounded := testwait.GiveUpAt(t)
	var err error
	select {
	case err = <-published:
	case <-fourth:
	case <-testwait.Context(t).Done():
	}
	select {
	case <-fourth:
		t.Fatalf("%v: the publish does not end at its CI bound", errAFourthSend)
	default:
	}
	if bounded && !time.Now().Before(giveUp) {
		t.Fatalf("the publish had not ended at the test's give-up, %s, with %d sends made", giveUp.Format(time.RFC3339Nano), len(counted.messages()))
	}
	sent := counted.messages()
	if !errors.Is(err, nats.ErrNoStreamResponse) || errors.Is(err, ErrUnacknowledged) {
		t.Fatalf("a CI publish no stream takes = %v, want nats.ErrNoStreamResponse without ErrUnacknowledged", err)
	}
	if asked := bounds.timeouts(); !slices.Contains(asked, ciPublishBound) || len(sent) != 3 {
		t.Fatalf("the publish asked its acknowledgement clock for %v and made %d sends (%v), want ciPublishBound (%s) among them and three sends: the test ends that bound alone, in the stream read after the third send", asked, len(sent), context.Cause(ctx), ciPublishBound)
	}
	mu.Lock()
	defer mu.Unlock()
	if gap, least := began3.Sub(answered2), promptRedialBase/2; gap < least {
		t.Fatalf("the pause clock moved %s from the second send's answer to the third send, want at least %s: the pause before a third send is never shorter", gap, least)
	}
}

func TestACIPublishEndsWhenItsBoundEndsInAPauseBetweenSends(t *testing.T) {
	t.Parallel()
	bounds := &endedBounds{}
	pauses := clocktest.New(time.Unix(0, 0))
	client, counted := ciCountedClient(t)
	client.publishAcknowledgementClock = bounds
	ctx := context.WithValue(testwait.Context(t), noStreamClockKey{}, pauses)
	published := make(chan error, 1)
	go func() {
		_, err := client.PublishCI(ctx, ciTestEnvelope)
		published <- err
	}()
	pauses.AwaitArmed(t, "the publish's pause after a no-stream answer", 1)
	sent := len(counted.messages())
	bounds.endCI()
	err := testwait.Receive(t, "the publish to end, its pause clock never moved, after the test ended its CI bound in that pause", published)
	if !errors.Is(err, nats.ErrNoStreamResponse) || errors.Is(err, ErrUnacknowledged) || len(counted.messages()) != sent {
		t.Fatalf("a CI publish whose bound ended in its pause after send %d = %v after %d sends, want nats.ErrNoStreamResponse without ErrUnacknowledged and no send after the bound ended", sent, err, len(counted.messages()))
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
