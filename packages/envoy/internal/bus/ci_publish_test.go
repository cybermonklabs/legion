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

func TestCICopyFencesReserveDistinctMarkersAndReuseThem(t *testing.T) {
	t.Parallel()
	client, _ := countedClient(t)
	js := client.JS()
	info, err := js.AddStream(&nats.StreamConfig{
		Name: ciCopyStream, Subjects: []string{topology.CICopiesSubjects}, Storage: nats.MemoryStorage,
	})
	if err != nil {
		t.Fatalf("make CI copy stream: %v", err)
	}
	ctx, stop := context.WithCancel(WithCICopyEpoch(rowWait(t), StreamEpoch(info.Created)))
	defer stop()

	publisher := &ciCopyReservationPublisher{
		JetStreamContext: js,
		held:             make(chan chan struct{}, 1),
		stop:             ctx.Done(),
	}
	client.mu.Lock()
	client.js = publisher
	client.mu.Unlock()
	publish := func(name string) error {
		item := ciTestEnvelope
		item.Topic = ciCopyReservationTestPrefix + name
		sequence, err := client.PublishStoredEachWithin(ctx, item, ciCopyStream, name, nil)
		if err == nil && sequence == 0 {
			return fmt.Errorf("the copy was acknowledged without a sequence")
		}
		return err
	}
	for _, wave := range []string{"first", "second"} {
		finished := make(chan error, 1)
		go func() { finished <- publish("held." + wave) }()
		release := testwait.Receive(t, "the "+wave+" copy to reserve a comparison subject", publisher.held)
		if err := publish("overlapping." + wave); err != nil {
			t.Errorf("the %s overlapping copy while its peer held a reservation: %v", wave, err)
		}
		close(release)
		if err := testwait.Receive(t, "the "+wave+" held copy to finish", finished); err != nil {
			t.Fatalf("the %s held copy: %v", wave, err)
		}
	}
	if got := publisher.conflicts; got != 0 {
		t.Errorf("the overlapping copies reused a reserved comparison subject %d times, want 0", got)
	}
	info, err = js.StreamInfo(ciCopyStream)
	if err != nil {
		t.Fatalf("read CI copy stream: %v", err)
	}
	if got := info.State.Msgs; got != 6 {
		t.Errorf("the copy stream contains %d messages, want 4 copies and only 2 markers", got)
	}
}

const ciCopyReservationTestPrefix = "envoy.ci.copies.reservations."

type ciCopyReservationPublisher struct {
	nats.JetStreamContext
	mu        sync.Mutex
	reserved  string
	conflicts int
	held      chan chan struct{}
	stop      <-chan struct{}
}

func (p *ciCopyReservationPublisher) PublishMsg(msg *nats.Msg, opts ...nats.PubOpt) (*nats.PubAck, error) {
	if !strings.HasPrefix(msg.Subject, ciCopyReservationTestPrefix) {
		return p.JetStreamContext.PublishMsg(msg, opts...)
	}
	marker := msg.Header.Get("Nats-Expected-Last-Subject-Sequence-Subject")
	if marker == "" || msg.Header.Get(nats.ExpectedLastSubjSeqHdr) == "" {
		return nil, fmt.Errorf("copy %s has no comparison subject or sequence", msg.Subject)
	}

	p.mu.Lock()
	if marker == p.reserved {
		p.conflicts++
		p.mu.Unlock()
		return nil, &nats.APIError{
			Code: 400, ErrorCode: nats.JSErrCodeStreamWrongLastSequenceConstant,
			Description: "last sequence by subject mismatch",
		}
	}
	if !strings.HasPrefix(msg.Subject, ciCopyReservationTestPrefix+"held.") {
		p.mu.Unlock()
		return p.JetStreamContext.PublishMsg(msg, opts...)
	}
	p.reserved = marker
	p.mu.Unlock()

	release := make(chan struct{})
	p.held <- release
	select {
	case <-release:
	case <-p.stop:
		return nil, context.Canceled
	}
	p.mu.Lock()
	p.reserved = ""
	p.mu.Unlock()
	return p.JetStreamContext.PublishMsg(msg, opts...)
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

type noStreamPauses struct {
	*clocktest.Fake
	asked chan time.Duration
}

func (p noStreamPauses) Sleep(ctx context.Context, d time.Duration) error {
	p.asked <- d
	return p.Fake.Sleep(ctx, d)
}

func TestACIPublishNoStreamTakesEndsWithinItsBound(t *testing.T) {
	t.Parallel()
	client, counted := ciCountedClient(t)
	bounds := &endedBounds{}
	client.publishAcknowledgementClock = bounds
	pauses := noStreamPauses{Fake: clocktest.New(time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)), asked: make(chan time.Duration)}
	ctx, stop := context.WithCancel(context.WithValue(context.WithValue(context.Background(), firstReadLimitKey{}, time.Hour), noStreamClockKey{}, pauses))
	defer stop()
	published := make(chan error, 1)
	go func() {
		_, err := client.PublishCI(ctx, ciTestEnvelope)
		published <- err
	}()
	paused := func(after int) time.Duration {
		t.Helper()
		pause := testwait.Receive(t, fmt.Sprintf("the publish to pause after send %d", after), pauses.asked)
		requireDrawnRedialWait(t, after, pause)
		if pause > 0 {
			pauses.AwaitArmed(t, fmt.Sprintf("the pause after send %d", after), 1)
		}
		return pause
	}
	pauses.Advance(paused(1))
	pauses.Advance(paused(2))
	paused(3)
	bounds.endCI()

	err := testwait.Receive(t, "the publish to end once its CI bound had ended in the pause after its third send", published)
	if !errors.Is(err, nats.ErrNoStreamResponse) || errors.Is(err, ErrUnacknowledged) {
		t.Fatalf("a CI publish no stream takes = %v, want nats.ErrNoStreamResponse without ErrUnacknowledged", err)
	}
	if asked, sent := bounds.timeouts(), counted.messages(); !slices.Contains(asked, ciPublishBound) || len(sent) != 3 {
		t.Fatalf("the publish asked its acknowledgement clock for %v and made %d sends (%v), want ciPublishBound (%s) among them and three sends", asked, len(sent), sent, ciPublishBound)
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
