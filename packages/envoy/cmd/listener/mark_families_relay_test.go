package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// privateFrameLimit is the rig's publish limit on the session-delivery connection: a message the
// stream takes at four times it is one whose frame, and so whose too-large notice, a relay would
// send in its place.
const privateFrameLimit = 4096

type privateFrameRig struct {
	*relayRig
	fake      *clocktest.Fake
	proxy     *testnats.Proxy
	sessionID string
	public    string
	standIn   *sessionStandIn
	wire      *deliveredWire
	acks      *ackWatch
	met       *metrics.Registry
	other     string
	withheld  float64
	holdReply atomic.Pointer[string]
	firstPull firstPullHook
}

func newPrivateFrameRig(t *testing.T, sessionID string) *privateFrameRig {
	t.Helper()
	url := testnats.URL(t)
	proxy := testnats.StartProxy(t, url)
	client := relayRigClient(t, url)
	carryMarkFamilies(t, client)
	consumers := newSessionConsumerRigWithConnections(t, client, url, proxy.URL(), nil, []bus.ConnectOption{bus.WithMaxPayloadCap(privateFrameLimit)})
	r := &privateFrameRig{relayRig: relayRigOver(t, consumers, url, relayPauseFirst, relayPauseMax, nil), fake: clocktest.New(time.Unix(0, 0)),
		proxy: proxy, sessionID: sessionID, public: "notifications.team.private-frame", met: metrics.New()}
	r.relays.clock = r.fake
	r.relays.markFamilyWithheld = r.met.NewCounter(markFamilyWithheldMetric, "test")
	r.deps.consumers.consumers.SetPullObserver(&r.firstPull)
	r.relays.setOwned(true)
	r.standIn = startSessionStandIn(t, url, sessionID, r.answer)
	r.wire = recordDelivered(t, url, sessionID)
	r.acks = watchAcks(t, url)
	r.subscribe(t, consumerRegistration(sessionID, "epoch-1", r.public))
	r.settle(t)
	r.other = "mark_family_other_" + id.New()
	js, err := jetstream.New(client.Conn)
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	if _, err := js.CreateOrUpdateConsumer(testwait.Context(t), bus.Stream, jetstream.ConsumerConfig{Durable: r.other, FilterSubjects: testMarkFamilies, AckPolicy: jetstream.AckExplicitPolicy}); err != nil {
		t.Fatalf("create another consumer of the mark families: %v", err)
	}
	return r
}

// answer answers every frame done, except the one first frame of the event holdReply names, whose
// reply the session holds.
func (r *privateFrameRig) answer(frame relayedFrame) []string {
	if held := r.holdReply.Load(); held != nil && *held == frame.item.EventID && r.holdReply.CompareAndSwap(held, nil) {
		return nil
	}
	return answerDone(frame)
}

// settle stores a public message and waits for the session to settle it, with every earlier frame:
// the consumer holds nothing for an acknowledgement and its ack floor passes the message.
func (r *privateFrameRig) settle(t *testing.T, again ...contracts.Envelope) uint64 {
	t.Helper()
	item, seq := r.storeEvent(t, r.public)
	requireEventuallyDelivered(t, r.standIn, item, listenerWaitBound(t), again...)
	awaitAckState(t, r.consumers, r.sessionID, 0, seq)
	return seq
}

func (r *privateFrameRig) storePrivate(t *testing.T, subject, size string) uint64 {
	t.Helper()
	if size == "too large" {
		_, seq := storeSized(t, r.relayRig, subject, 4*privateFrameLimit)
		return seq
	}
	_, seq := r.storeEvent(t, subject)
	return seq
}

func (r *privateFrameRig) withheldCount() float64 {
	value, _ := bodySeriesValue(string(r.met.Text(markFamilyWithheldMetric)), markFamilyWithheldMetric)
	return value
}

// awaitWithheld waits for the counter to count deliveries more withheld deliveries of the private
// message at seq, failing at once on a frame of it published meanwhile.
func (r *privateFrameRig) awaitWithheld(t *testing.T, seq uint64, deliveries int) {
	t.Helper()
	r.withheld += float64(deliveries)
	testwait.Until(t, fmt.Sprintf("%s to count %v withheld deliveries", markFamilyWithheldMetric, r.withheld), func() (float64, bool) {
		r.wire.requireNone(t, seq)
		got := r.withheldCount()
		return got, got == r.withheld
	})
}

// requireWithheld reads the counter once the run has restarted on a reduced filter: the delivery's
// withholding counted before the rewind that restart follows.
func (r *privateFrameRig) requireWithheld(t *testing.T, deliveries int) {
	t.Helper()
	r.withheld += float64(deliveries)
	if got := r.withheldCount(); got != r.withheld {
		t.Fatalf("%s counts %v withheld deliveries once the run restarted on a reduced filter, want %v", markFamilyWithheldMetric, got, r.withheld)
	}
}

// awaitFilterPrivate waits for a restart's filter naming no mark family on the session's consumer,
// failing at once on a frame of the private message at seq published meanwhile.
func (r *privateFrameRig) awaitFilterPrivate(t *testing.T, seq uint64) {
	t.Helper()
	testwait.Until(t, "the relay's restart to write a filter naming no mark family on "+r.sessionID+"'s consumer", func() (string, bool) {
		r.wire.requireNone(t, seq)
		info, err := r.consumers.Info(testwait.Context(t), r.sessionID)
		if errors.Is(err, bus.ErrSessionConsumerNotFound) {
			return "no consumer, as between a restart's delete and its create", false
		}
		if err != nil {
			t.Fatalf("read %s's consumer: %v", r.sessionID, err)
		}
		filters := append(slices.Clone(info.Config.FilterSubjects), info.Config.FilterSubject)
		return fmt.Sprint(filters), !slices.ContainsFunc(filters, namesAMarkFamily)
	})
}

// requirePrivate holds what a withheld private message at seq leaves, once the public message at
// after, stored behind it, is settled: nothing of it published to the session, its delivery
// acknowledged on the session's consumer alone, the stream message kept, no frame or delivery
// identity of it on the relay, and the session owed a refilter.
func (r *privateFrameRig) requirePrivate(t *testing.T, seq, after uint64) {
	t.Helper()
	if seq >= after {
		t.Fatalf("UNKNOWN: the public message at %d is not behind the private one at %d", after, seq)
	}
	r.wire.requireNone(t, seq)
	consumer := r.sessionConsumer(t, r.sessionID)
	testwait.WithinPolling(t, 10*time.Second, 10*time.Millisecond, fmt.Sprintf("an acknowledgement of the private message at %d on %s's consumer", seq, r.sessionID), func() bool {
		return slices.ContainsFunc(r.acks.of(consumer.Name, seq), func(record ackRecord) bool { return record.answer == "+ACK" })
	})
	if acked := r.acks.of(r.other, seq); len(acked) != 0 {
		t.Fatalf("the relay answered the private message at %d on another consumer: %v", seq, acked)
	}
	if _, err := r.harness.client.JS().GetMsg(bus.Stream, seq); err != nil {
		t.Fatalf("read the private message at %d from the stream: %v, want it kept", seq, err)
	}
	r.relays.framesMu.Lock()
	for token, frame := range r.relays.frames {
		if frame.streamSeq == seq {
			t.Errorf("the relay holds frame %s of the private message at %d", token, seq)
		}
	}
	for record := range r.relays.records {
		for key := range record.identities {
			if record.sessionID == r.sessionID && key.seq == seq {
				t.Errorf("the relay recorded a delivery of the private message at %d", seq)
			}
		}
	}
	r.relays.framesMu.Unlock()
	if _, owed := r.relays.markRefilters.snapshot()[r.sessionID]; !owed {
		t.Errorf("the relay withheld the private message at %d and owes no refilter of %s", seq, r.sessionID)
	}
}

func (r *privateFrameRig) requireOtherConsumerUntouched(t *testing.T, stored int) {
	t.Helper()
	js, err := jetstream.New(r.harness.client.Conn)
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	consumer, err := js.Consumer(testwait.Context(t), bus.Stream, r.other)
	if err != nil {
		t.Fatalf("read the other consumer: %v", err)
	}
	info := consumer.CachedInfo()
	if info.NumAckPending != 0 || info.AckFloor.Stream != 0 || info.NumPending != uint64(stored) {
		t.Errorf("the other consumer of the mark families holds %d pending, %d awaiting an acknowledgement, ack floor %d, want all %d private messages pending and none answered",
			info.NumPending, info.NumAckPending, info.AckFloor.Stream, stored)
	}
}

// firstPullHook runs armed once, before the first pull request of the next relay restart.
type firstPullHook struct {
	mu    sync.Mutex
	armed func()
}

func (h *firstPullHook) arm(run func()) {
	h.mu.Lock()
	h.armed = run
	h.mu.Unlock()
}

func (h *firstPullHook) BeforeRequest(_ context.Context, request bus.PullRequest) {
	if request.Kind != bus.PullRequestFirst {
		return
	}
	h.mu.Lock()
	run := h.armed
	h.armed = nil
	h.mu.Unlock()
	if run != nil {
		run()
	}
}

func (h *firstPullHook) RequestSent(bus.PullRequest, error) {}

type deliveredWire struct {
	mu     sync.Mutex
	frames []natsgo.Header
}

// recordDelivered records every frame and notice published on sessionID's deliver subject, as a
// subscriber of that subject reads them.
func recordDelivered(t *testing.T, url, sessionID string) *deliveredWire {
	t.Helper()
	w := &deliveredWire{}
	conn := testnats.Connect(t, url)
	if _, err := conn.Subscribe(bus.DeliverSubject(sessionID), func(msg *natsgo.Msg) {
		if msg.Header.Get(bus.ConnectionProbeHeader) == "1" {
			return
		}
		w.mu.Lock()
		w.frames = append(w.frames, msg.Header)
		w.mu.Unlock()
	}); err != nil {
		t.Fatalf("subscribe to %s's deliver subject: %v", sessionID, err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the deliver subject's subscription: %v", err)
	}
	return w
}

func (w *deliveredWire) requireNone(t *testing.T, seq uint64) {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, header := range w.frames {
		if header.Get(bus.RelayHeaderStreamSeq) == strconv.FormatUint(seq, 10) {
			t.Fatalf("the session's deliver subject carried a frame of the private message at %d: subject %q", seq, header.Get(bus.RelayHeaderSubject))
		}
	}
}

type privateFramePath struct {
	name       string
	deliveries int
	withhold   func(t *testing.T, r *privateFrameRig, subject, size string) (seq, after uint64)
}

var privateFramePaths = []privateFramePath{
	{name: "ordinary pull", deliveries: 1, withhold: func(t *testing.T, r *privateFrameRig, subject, size string) (uint64, uint64) {
		r.widenToMarkFamilies(t, r.sessionID)
		seq := r.storePrivate(t, subject, size)
		r.awaitFilterPrivate(t, seq)
		r.requireWithheld(t, 1)
		return seq, r.settle(t)
	}},
	{name: "prefetched behind a public frame", deliveries: 1, withhold: func(t *testing.T, r *privateFrameRig, subject, size string) (uint64, uint64) {
		r.widenToMarkFamilies(t, r.sessionID)
		held := listenerTestEnvelope(r.public, "private-frame-"+id.New())
		r.holdReply.Store(&held.EventID)
		if _, err := r.harness.client.JS().Publish(r.public, marshalListenerEnvelope(t, held)); err != nil {
			t.Fatalf("store the public message: %v", err)
		}
		seq := r.storePrivate(t, subject, size)
		requireFrames(t, r.standIn.receive(t, 1), held)
		r.awaitFilterPrivate(t, seq)
		r.requireWithheld(t, 1)
		return seq, r.settle(t, held)
	}},
	{name: "pause probe", deliveries: 1, withhold: func(t *testing.T, r *privateFrameRig, subject, size string) (uint64, uint64) {
		r.widenToMarkFamilies(t, r.sessionID)
		held := listenerTestEnvelope(r.public, "private-frame-"+id.New())
		r.holdReply.Store(&held.EventID)
		if _, err := r.harness.client.JS().Publish(r.public, marshalListenerEnvelope(t, held)); err != nil {
			t.Fatalf("store the public message: %v", err)
		}
		paused := r.standIn.receive(t, 1)
		requireFrames(t, paused, held)
		expireReceiptWait(t, r.fake)
		backoff := r.fake.Now().Add(relayPauseFirst)
		r.fake.AwaitArmedAt(t, "the paused relay's probe", backoff)
		seq := r.storePrivate(t, subject, size)
		delivery := r.fetch(t, seq)
		meta, err := delivery.Metadata()
		if err != nil {
			t.Fatalf("read the private delivery's metadata: %v", err)
		}
		withHeldRelayFrame(t, r.relayRig, paused[0], func(frame *relayFrame) {
			frame.subject, frame.streamSeq, frame.storedAt, frame.delivered, frame.acker = delivery.Subject(), seq, meta.Timestamp, meta.NumDelivered, delivery
		})
		r.fake.Set(backoff)
		r.awaitFilterPrivate(t, seq)
		r.requireWithheld(t, 1)
		return seq, r.settle(t, held)
	}},
	{name: "delivered again after a restart at the ack floor", deliveries: 2, withhold: func(t *testing.T, r *privateFrameRig, subject, size string) (uint64, uint64) {
		r.widenToMarkFamilies(t, r.sessionID)
		_, last := r.streamSeqs(t)
		seq := last + 1
		consumer := r.sessionConsumer(t, r.sessionID).Name
		dropped := r.proxy.DropPublishes(fmt.Sprintf("$JS.ACK.%s.%s.1.%d.", bus.Stream, consumer, seq))
		var hookErr atomic.Pointer[error]
		r.firstPull.arm(func() {
			fail := func(err error) { hookErr.Store(&err) }
			if held := len(dropped.Publishes()); held != 1 {
				fail(fmt.Errorf("the restart after the private delivery began with %d of its acknowledgements held, want 1", held))
			}
			dropped.Release()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			info, err := r.consumers.Info(ctx, r.sessionID)
			if err != nil {
				fail(fmt.Errorf("read %s's consumer under the restart: %w", r.sessionID, err))
				return
			}
			wide := append(slices.Clone(info.Config.FilterSubjects), testMarkFamilies...)
			if err := r.consumers.UpdateFilter(ctx, r.sessionID, wide); err != nil {
				fail(fmt.Errorf("write an older listener's filter under the restart: %w", err))
			}
		})
		if stored := r.storePrivate(t, subject, size); stored != seq {
			t.Fatalf("UNKNOWN: the private message was stored at %d, want %d, whose acknowledgement the proxy holds", stored, seq)
		}
		r.awaitWithheld(t, seq, 2)
		if err := hookErr.Load(); err != nil {
			t.Fatal(*err)
		}
		r.awaitFilterPrivate(t, seq)
		return seq, r.settle(t)
	}},
}

// fetch takes the delivery of the private message at seq from the session's consumer, as a relay's
// pull would have taken it before the relay paused.
func (r *privateFrameRig) fetch(t *testing.T, seq uint64) jetstream.Msg {
	t.Helper()
	js, err := jetstream.New(r.harness.client.Conn)
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	consumer, err := js.Consumer(testwait.Context(t), bus.Stream, r.sessionConsumer(t, r.sessionID).Name)
	if err != nil {
		t.Fatalf("open %s's consumer: %v", r.sessionID, err)
	}
	batch, err := consumer.Fetch(1, jetstream.FetchMaxWait(5*time.Second))
	if err != nil {
		t.Fatalf("fetch from %s's consumer: %v", r.sessionID, err)
	}
	for msg := range batch.Messages() {
		meta, err := msg.Metadata()
		if err != nil || meta.Sequence.Stream != seq {
			t.Fatalf("fetched %v (%v) from %s's consumer, want the private message at %d", meta, err, r.sessionID, seq)
		}
		return msg
	}
	t.Fatalf("fetched nothing from %s's consumer, want the private message at %d: %v", r.sessionID, seq, errors.Join(batch.Error()))
	return nil
}

func TestTheRelayNeverSendsAMarkFamilyFrame(t *testing.T) {
	t.Parallel()
	for index, path := range privateFramePaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			r := newPrivateFrameRig(t, "ses_private_frame_"+strconv.Itoa(index))
			stored := 0
			for _, size := range []string{"normal", "too large"} {
				for _, subject := range []string{native.OwnerWakePrefix + "owner-a", native.MarkOwnerPrefix + "owner-a." + r.sessionID} {
					seq, after := path.withhold(t, r, subject, size)
					r.requirePrivate(t, seq, after)
					stored++
				}
			}
			if got, want := r.withheldCount(), float64(stored*path.deliveries); got != want {
				t.Errorf("%s counts %v withheld deliveries, want %v", markFamilyWithheldMetric, got, want)
			}
			r.requireOtherConsumerUntouched(t, stored)
		})
	}
}
