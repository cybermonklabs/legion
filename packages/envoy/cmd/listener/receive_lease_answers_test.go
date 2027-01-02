package main

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func stopReceiver(rig *receiverRig) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rig.receiver.Stop(ctx)
}

func TestAPodKilledWhileItWaitsOutABindingLeavesTheWaitToTheNextPod(t *testing.T) {
	const machineID = "binding-record"
	consumer := bus.ListenerDurable(machineID)
	for _, row := range []string{
		"control: an absent record", "a killed waiter", "a stopped waiter",
		"a take whose answer is lost", "a take answered past its validity", "a read back answered past the validity",
		"a clean release, then a roll back", "a clean release after a lost node, then a roll back",
	} {
		t.Run(row, func(t *testing.T) {
			uri := testnats.URL(t)
			switch row {
			case "a clean release, then a roll back":
				handle, _ := recordingHandler()
				first := startReceiverRigOnHeldLeaseClock(t, uri, machineID, "first", handle, testReceiveTiming(), patientLeaseTiming())
				first.awaitState(t, receiveActive, 10*time.Second)
				first.awaitRecord(t, "subscribed", func(record leaseRecord) bool { return record.Subscribed })
				stopReceiver(first)
				requireDrainedRecord(t, first)
			case "a clean release after a lost node, then a roll back":
				first, dead := startReceiverRigBesideALostNode(t, uri, machineID, testReceiveTiming())
				closed := dead.StatusChanged(natsgo.SubscriptionClosed)
				if err := dead.Drain(); err != nil {
					t.Fatalf("end the lost node's binding: %v", err)
				}
				testwait.Receive(t, "the lost node's binding to end", closed)
				stopReceiver(first)
				requireDrainedRecord(t, first)
			}
			setup := testnats.Connect(t, uri)
			t.Cleanup(setup.Close)
			js, err := setup.JetStream()
			if err != nil {
				t.Fatalf("open JetStream: %v", err)
			}
			if _, err := js.ConsumerInfo(bus.Stream, consumer); err == nil {
				if err := js.DeleteConsumer(bus.Stream, consumer); err != nil {
					t.Fatalf("delete the durable before the old build makes its own: %v", err)
				}
			}
			old, binding := durableHeldElsewhere(t, uri, consumer)
			before, err := old.JS().ConsumerInfo(bus.Stream, consumer)
			if err != nil {
				t.Fatalf("read the old build's durable: %v", err)
			}
			if row == "a killed waiter" || row == "a stopped waiter" {
				handle, _ := recordingHandler()
				waiter := startReceiverRigOnHeldLeaseClock(t, uri, machineID, "waiter", handle, testReceiveTiming(), patientLeaseTiming())
				waiter.awaitState(t, receiveAwaitingBinding, 10*time.Second)
				if row == "a killed waiter" {
					waiter.lease.bucket().Conn().Close()
					waiter.client.Close()
				} else {
					stopReceiver(waiter)
				}
			}

			handle, received := recordingHandler()
			next := newReceiverRig(t, uri, machineID, "next", handle, testReceiveTiming(), patientLeaseTiming())
			fake := clocktest.New(time.Now())
			next.lease.now = fake.Now
			kv := next.lease.bucket()
			take := &leaseTakeAnswerWatch{KeyValue: kv.WatchHandle()}
			pass := func() { fake.Advance(next.lease.cfg.ttl - next.lease.cfg.margin) }
			switch row {
			case "a take whose answer is lost":
				take.lose = true
			case "a take answered past its validity":
				take.afterWrite = pass
			case "a read back answered past the validity":
				take.afterRead = pass
			}
			next.lease.kv = bus.NewKeyValue(kv.Legacy(), take, kv.Streams())
			next.lease.Start(context.Background(), nil)
			next.receiver.Start(nil)
			if row == "a killed waiter" {
				waitFor(t, "the next pod to read the killed waiter's record", func() bool { return next.lease.Status().ActiveInstance == "waiter" })
				fake.Advance(patientLeaseTiming().ttl)
			}
			var state receiveState
			waitFor(t, "the next pod to hold and to judge the binding", func() bool {
				state = next.receiver.report().State
				return next.lease.Holding() && (state == receiveActive || state == receiveAwaitingBinding)
			})
			if (take.lose || take.afterWrite != nil) && !take.written.Load() {
				t.Fatalf("the %q row never applied its take fault", row)
			}
			if take.afterRead != nil && !take.read.Load() {
				t.Fatalf("the %q row never delayed its read-back", row)
			}
			if state != receiveAwaitingBinding {
				t.Errorf("the next pod is %s beside the old build's binding, want it waiting the binding out: %+v", state, next.lease.Status())
			}
			publishDurable(t, old, "for the old build alone")
			noneReceived(t, received, 200*time.Millisecond, "the pod that waits on the old build")
			after, err := old.JS().ConsumerInfo(bus.Stream, consumer)
			if err != nil {
				t.Fatalf("read the old build's durable again: %v", err)
			}
			if !binding.IsValid() || !after.PushBound || !reflect.DeepEqual(before.Config, after.Config) {
				t.Fatalf("the waiting pod changed the old build's durable: before %+v, after %+v", before.Config, after.Config)
			}

			old.Close()
			next.awaitState(t, receiveActive, 10*time.Second)
			publishDurable(t, next.client, "for the next pod")
			if got := awaitReceived(t, received, 10*time.Second, "the next pod once the binding ended"); got.data != "for the next pod" {
				t.Fatalf("the next pod received %q first, want its own message", got.data)
			}
		})
	}
}

func startReceiverRigBesideALostNode(t *testing.T, uri, machineID string, timing receiveConfig) (*receiverRig, *natsgo.Subscription) {
	t.Helper()
	putLeaseRecord(t, uri, machineID, `{"holder":"dead","boot":"dead","acquisition_id":"dead-take","subscribed":true}`)
	_, dead := bindAsAHolder(t, uri, machineID, func(*natsgo.Msg) {})
	handle, _ := recordingHandler()
	rig := startReceiverRigTakingAnExpiredRecord(t, uri, machineID, "first", handle, timing, patientLeaseTiming())
	rig.awaitState(t, receiveActive, 10*time.Second)
	rig.awaitRecord(t, "subscribed beside the lost node's binding", func(record leaseRecord) bool { return record.StaleBinding && record.Subscribed })
	return rig, dead
}

// NATS answers a drain before its consumer stops counting as push-bound. A second subscription on
// the stopping pod's delivery subject makes that gap certain.
func TestACleanStopReadsItsDurableAgainOnlyWhereTheAnswerClearsAStaleBinding(t *testing.T) {
	const machineID = "late-unbound"
	for _, row := range []struct {
		name                         string
		lostNode, releaseFails, ends bool
	}{
		{name: "the released record is stale and the binding ends late", lostNode: true, ends: true},
		{name: "the released record is stale, its first release failed and the binding ends late", lostNode: true, releaseFails: true, ends: true},
		{name: "the released record is stale, its first release failed and the binding stays", lostNode: true, releaseFails: true},
		{name: "the released record is not stale and a successor is bound"},
	} {
		t.Run(row.name, func(t *testing.T) {
			uri := testnats.URL(t)
			timing := testReceiveTiming()
			if row.ends {
				timing.handBackRead = 5 * time.Second
			}
			var rig *receiverRig
			if row.lostNode {
				var dead *natsgo.Subscription
				rig, dead = startReceiverRigBesideALostNode(t, uri, machineID, timing)
				if err := dead.Unsubscribe(); err != nil {
					t.Fatalf("end the lost node's binding: %v", err)
				}
			} else {
				handle, _ := recordingHandler()
				rig = startReceiverRigOnHeldLeaseClock(t, uri, machineID, "first", handle, timing, patientLeaseTiming())
				rig.awaitState(t, receiveActive, 10*time.Second)
			}
			rig.awaitRecord(t, "subscribed and settled", func(record leaseRecord) bool { return record.Subscribed && !record.Unsettled })
			if row.releaseFails {
				kv := rig.lease.bucket()
				rig.lease.mu.Lock()
				rig.lease.kv = bus.NewKeyValue(kv.Legacy(), &firstReleaseFails{KeyValue: kv.WatchHandle()}, kv.Streams())
				rig.lease.mu.Unlock()
			}

			watcher := testnats.Connect(t, uri)
			t.Cleanup(watcher.Close)
			late, err := watcher.SubscribeSync(rig.receiver.report().Subject)
			if err != nil {
				t.Fatalf("subscribe beside the stopping pod: %v", err)
			}
			reads, err := watcher.SubscribeSync("$JS.API.CONSUMER.INFO." + bus.Stream + "." + rig.consumer)
			if err != nil {
				t.Fatalf("watch the reads of the durable: %v", err)
			}
			if err := watcher.Flush(); err != nil {
				t.Fatalf("flush the watcher's subscriptions: %v", err)
			}
			first := make(chan error, 1)
			go func() {
				_, err := reads.NextMsg(10 * time.Second)
				if err == nil && row.ends {
					err = late.Unsubscribe()
				}
				first <- err
			}()
			stopReceiver(rig)
			if err := testwait.Receive(t, "the stop's first read of the durable", first); err != nil {
				t.Fatalf("the stop's first read of the durable: %v", err)
			}

			if row.ends {
				requireDrainedRecord(t, rig)
				return
			}
			rig.awaitRecord(t, "released with the binding evidence it had", func(record leaseRecord) bool {
				return record.Released && !record.Subscribed && record.StaleBinding == row.lostNode
			})
			if err := watcher.Flush(); err != nil {
				t.Fatalf("flush the watcher after the stop: %v", err)
			}
			if again, _, err := reads.Pending(); err != nil || (again != 0) != row.releaseFails {
				t.Fatalf("the stop read the durable %d times after its first read (%v), want more reads only once a later release wrote the stale binding: %t", again, err, row.releaseFails)
			}
		})
	}
}

func requireDrainedRecord(t *testing.T, rig *receiverRig) {
	t.Helper()
	rig.awaitRecord(t, "released with no binding evidence", func(record leaseRecord) bool {
		return record.Released && !record.Subscribed && !record.StaleBinding
	})
}

type leaseTakeAnswerWatch struct {
	jetstream.KeyValue
	written    atomic.Bool
	read       atomic.Bool
	lose       bool
	afterWrite func()
	afterRead  func()
}

func (k *leaseTakeAnswerWatch) answer(revision uint64, err error) (uint64, error) {
	if err != nil || !k.written.CompareAndSwap(false, true) {
		return revision, err
	}
	if k.afterWrite != nil {
		k.afterWrite()
	}
	if k.lose {
		return 0, natsgo.ErrTimeout
	}
	return revision, nil
}

func (k *leaseTakeAnswerWatch) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	return k.answer(k.KeyValue.Create(ctx, key, value, opts...))
}

func (k *leaseTakeAnswerWatch) Update(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	return k.answer(k.KeyValue.Update(ctx, key, value, last))
}

func (k *leaseTakeAnswerWatch) Get(ctx context.Context, key string) (jetstream.KeyValueEntry, error) {
	entry, err := k.KeyValue.Get(ctx, key)
	if k.afterRead != nil && k.written.Load() && k.read.CompareAndSwap(false, true) {
		k.afterRead()
	}
	return entry, err
}

func TestATermHandlesOnlyItsOwnMessages(t *testing.T) {
	t.Run("a message queued in an ended term", func(t *testing.T) {
		for _, ended := range []bool{false, true} {
			t.Run(fmt.Sprintf("ended %v", ended), func(t *testing.T) {
				r := newLeaseAnswerRig(t)
				r.step(r.a)
				term := r.a.Status().Term
				if ended {
					r.advance(leaseTTL)
					r.step(r.a)
					if status := r.a.Status(); !status.Holding || status.Term == term {
						t.Fatalf("control: %+v, want pod-a holding a later term", status)
					}
				}
				var handled atomic.Int32
				receiver := &durableReceiver{durableReceiverOptions: durableReceiverOptions{
					handle: func(context.Context, *natsgo.Msg) { handled.Add(1) },
				}}
				receiver.lease.Store(r.a.lease)
				message := &natsgo.Msg{Data: []byte("queued")}
				old := &receiveTerm{
					queue:     make(chan *natsgo.Msg, 1),
					closing:   make(chan struct{}),
					handled:   make(chan struct{}),
					unsettled: map[*natsgo.Msg]struct{}{message: {}},
				}
				old.leaseTerm.Store(term)
				old.queue <- message
				go old.handle(receiver)
				testwait.Eventually(t, "the term to finish with its queue", func() bool { return old.unsettledCount() == 0 })
				old.stopHandling()
				testwait.Receive(t, "the term's handler to return", old.handled)
				if got, want := handled.Load() == 1, !ended; got != want {
					t.Fatalf("the queued message was handled %v, want %v", got, want)
				}
			})
		}
	})

	t.Run("a lease call left unanswered past the validity", func(t *testing.T) {
		handle, _ := recordingHandler()
		timing := productionLeaseConfig()
		timing.renewEvery, timing.ttl, timing.margin = 100*time.Millisecond, 4*time.Second, 2*time.Second
		rig := newReceiverRig(t, testnats.URL(t), "blocked-renewal", "pod-a", handle, testReceiveTiming(), timing)
		relays := &sessionRelays{delivery: &sessionDelivery{}, bindings: &bindEvidenceHolder{}, logger: logging.New("expiry-test")}
		rig.receiver.relays = relays
		loopStopped := make(chan struct{})
		rig.lease.Start(context.Background(), nil)
		rig.receiver.Start(func(ctx context.Context) []<-chan struct{} {
			go func() {
				<-ctx.Done()
				close(loopStopped)
			}()
			return []<-chan struct{}{loopStopped}
		})
		rig.awaitState(t, receiveActive, 10*time.Second)
		waitFor(t, "control: the receiving term to own the session relays", relays.owned.Load)
		kv := rig.lease.bucket()
		blocked := &leaseBlockedWatch{KeyValue: kv.WatchHandle(), started: make(chan struct{}), release: make(chan struct{})}
		unblock := sync.OnceFunc(func() { close(blocked.release) })
		defer unblock()
		rig.lease.mu.Lock()
		rig.lease.kv = bus.NewKeyValue(kv.Legacy(), blocked, kv.Streams())
		rig.lease.mu.Unlock()
		testwait.Receive(t, "a renewal to be left unanswered", blocked.started)
		validUntil := rig.lease.Status().ValidUntil
		beforeTakeover := validUntil.Add(timing.margin)
		testwait.Receive(t, "the holder's loops to stop while the renewal is unanswered", loopStopped)
		if at := time.Now(); !at.Before(beforeTakeover) {
			t.Fatalf("holder loops stopped at %s, want before a standby can take at %s (validity %s plus margin %s)",
				at, beforeTakeover, validUntil, timing.margin)
		}
		testwait.Eventually(t, "the ended term to give up the session relays", func() bool { return !relays.owned.Load() })
		if at := time.Now(); !at.Before(beforeTakeover) {
			t.Fatalf("relay ownership ended at %s, want before a standby can take at %s (validity %s plus margin %s)",
				at, beforeTakeover, validUntil, timing.margin)
		}
		if rig.lease.Holding() || rig.receiver.report().State == receiveActive || blocked.answered.Load() {
			t.Fatalf("holding %v, receive state %s, renewal answered %v; want the term over before the answer",
				rig.lease.Holding(), rig.receiver.report().State, blocked.answered.Load())
		}
	})
}

type leaseBlockedWatch struct {
	jetstream.KeyValue
	once     sync.Once
	started  chan struct{}
	release  chan struct{}
	answered atomic.Bool
}

func (k *leaseBlockedWatch) Update(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	k.once.Do(func() { close(k.started) })
	<-k.release
	k.answered.Store(true)
	return k.KeyValue.Update(ctx, key, value, last)
}

type remadeLeaseBucketRig struct {
	old, next                 *receiverRig
	oldRelays, nextRelays     *sessionRelays
	oldReceived, nextReceived <-chan receivedMessage
	oldClock                  *clocktest.Fake
	renewal                   *leaseBlockedWatch
	oldSubscription           *natsgo.Subscription
	oldUnsubscribed           <-chan natsgo.SubStatus
	ending                    chan struct{}
	unsubscribe               func()
	nextReceiving             *pausedLine
}

func newRemadeLeaseBucketRig(t *testing.T) *remadeLeaseBucketRig {
	t.Helper()
	uri := testnats.URL(t)
	const machineID = "remade-bucket-overlap"
	r := &remadeLeaseBucketRig{
		oldClock: clocktest.New(time.Now()),
		ending:   make(chan struct{}),
	}
	oldHandle, oldReceived := recordingHandler()
	r.oldReceived = oldReceived
	r.old = newReceiverRig(t, uri, machineID, "pod-old", oldHandle, testReceiveTiming(), patientLeaseTiming())
	r.old.lease.now = r.oldClock.Now
	r.oldRelays = &sessionRelays{delivery: &sessionDelivery{}, bindings: &bindEvidenceHolder{}, logger: r.old.receiver.logger}
	r.old.receiver.relays = r.oldRelays
	proceed := make(chan struct{})
	r.unsubscribe = sync.OnceFunc(func() { close(proceed) })
	t.Cleanup(r.unsubscribe)
	stopObserving := sync.OnceFunc(func() {
		close(r.ending)
		<-proceed
	})
	r.old.receiver.observeSessionConsumerEnds = func(context.Context) func() { return stopObserving }
	kv := r.old.lease.bucket()
	r.renewal = &leaseBlockedWatch{KeyValue: kv.WatchHandle(), started: make(chan struct{}), release: make(chan struct{})}
	r.old.lease.kv = bus.NewKeyValue(kv.Legacy(), r.renewal, kv.Streams())
	r.old.lease.Start(context.Background(), nil)
	r.old.receiver.Start(nil)
	t.Cleanup(func() {
		r.old.lease.mu.Lock()
		stop, done := r.old.lease.stop, r.old.lease.done
		r.old.lease.mu.Unlock()
		stop()
		close(r.renewal.release)
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if !closedWithin(ctx, done) {
			t.Error("the old holder's blocked renewal did not return during cleanup")
		}
	})
	r.old.awaitState(t, receiveActive, 10*time.Second)
	waitFor(t, "the old holder to own its session relays", r.oldRelays.owned.Load)
	testwait.Receive(t, "the old holder's renewal to remain unanswered", r.renewal.started)
	r.oldSubscription = r.old.term().sub
	r.oldUnsubscribed = r.oldSubscription.StatusChanged(natsgo.SubscriptionClosed)
	dropListenerState(t, kv)
	remakeListenerState(t, kv)

	nextHandle, nextReceived := recordingHandler()
	r.nextReceived = nextReceived
	r.next = newReceiverRig(t, uri, machineID, "pod-new", nextHandle, testReceiveTiming(), patientLeaseTiming())
	r.next.lease.now = clocktest.New(r.oldClock.Now()).Now
	r.nextRelays = &sessionRelays{delivery: &sessionDelivery{}, bindings: &bindEvidenceHolder{}, logger: r.next.receiver.logger}
	r.next.receiver.relays = r.nextRelays
	r.nextReceiving = newPausedLine(t, r.next.logs, `"msg":"durable receiving"`)
	t.Cleanup(func() {
		r.unsubscribe()
		r.nextReceiving.letGo()
	})
	r.next.receiver.logger = logging.NewWithWriter(machineID, r.nextReceiving)
	r.next.lease.Start(context.Background(), nil)
	r.next.receiver.Start(nil)
	waitFor(t, "the new pod to judge the old holder's binding", func() bool {
		select {
		case <-r.nextReceiving.reached:
			return true
		default:
			return r.next.receiver.report().State == receiveAwaitingBinding
		}
	})
	if !r.old.lease.Holding() || !r.next.lease.Holding() || r.renewal.answered.Load() {
		t.Fatalf("old holding %v, new holding %v, old renewal answered %v; want both holding with the old renewal unanswered",
			r.old.lease.Holding(), r.next.lease.Holding(), r.renewal.answered.Load())
	}
	if status := r.next.lease.Status(); status.How != leaseTakenAbsent || status.StaleBinding {
		t.Fatalf("the new pod's lease is %+v, want a fresh take of the remade bucket with no stale-binding evidence", status)
	}
	if !r.oldSubscription.IsValid() {
		t.Fatal("the old holder unsubscribed before the lease overlap was established")
	}
	return r
}

func (r *remadeLeaseBucketRig) pauseBeforeUnsubscribe(t *testing.T) {
	t.Helper()
	r.nextReceiving.letGo()
	r.oldClock.Advance(r.old.lease.cfg.ttl)
	r.old.lease.signal()
	testwait.Receive(t, "the old holder to end before unsubscribing", r.ending)
	if !r.oldSubscription.IsValid() {
		t.Fatal("the old holder unsubscribed before its observer stopped")
	}
	info, err := r.old.client.JS().ConsumerInfo(bus.Stream, r.old.consumer)
	if err != nil || !info.PushBound {
		t.Fatalf("the old holder's binding before unsubscribe: %+v, %v; want the durable still push-bound", info, err)
	}
	if r.renewal.answered.Load() {
		t.Fatal("the old holder's renewal answered before its subscription ended")
	}
}

func (r *remadeLeaseBucketRig) recoverAfterUnsubscribe(t *testing.T) {
	t.Helper()
	r.unsubscribe()
	testwait.Receive(t, "the old holder's subscription to close", r.oldUnsubscribed)
	r.next.awaitState(t, receiveActive, 10*time.Second)
	waitFor(t, "the new holder to own the session relays after unsubscribe", r.nextRelays.owned.Load)
	publishDurable(t, r.next.client, "after the old holder unsubscribed")
	if got := awaitReceived(t, r.nextReceived, 10*time.Second, "delivery after the old holder unsubscribed"); got.data != "after the old holder unsubscribed" {
		t.Fatalf("the new holder delivered %q, want the message published after unsubscribe", got.data)
	}
}

func TestATermSettlesWhatTheDurableShowsOutstanding(t *testing.T) {
	for _, known := range []bool{false, true} {
		t.Run(fmt.Sprintf("the next pod had read the lost record %v", known), func(t *testing.T) {
			uri := testnats.URL(t)
			acks := watchAcks(t, uri)
			const machineID = "outstanding-order"
			inHand, finish := make(chan struct{}, 1), make(chan struct{})
			finishFirst := sync.OnceFunc(func() { close(finish) })
			defer finishFirst()
			holderTiming := patientLeaseTiming()
			holderTiming.ttl, holderTiming.margin = time.Minute, time.Minute-2*time.Second
			a := startReceiverRig(t, uri, machineID, "pod-a", func(ctx context.Context, msg *natsgo.Msg) {
				inHand <- struct{}{}
				<-finish
				deliveryMessage{mode: durableDelivery, msg: msg, ctx: ctx}.finalize(false)
			}, testReceiveTiming(), holderTiming)
			a.awaitState(t, receiveActive, 10*time.Second)
			handle, received := recordingHandler()
			var b *receiverRig
			if known {
				b = startReceiverRig(t, uri, machineID, "pod-b", handle, testReceiveTiming(), patientLeaseTiming())
				waitFor(t, "pod-b to read pod-a's record", func() bool { return b.lease.Status().ActiveInstance == "pod-a" })
			}
			for range 50 {
				if _, err := a.lease.bucket().Put("filler", []byte("{}")); err != nil {
					t.Fatalf("move the bucket's revision on: %v", err)
				}
			}
			waitFor(t, "pod-a to renew past the revisions of a bucket made again", func() bool {
				entry, err := a.lease.bucket().Get(a.lease.key)
				return err == nil && entry.Revision() > 50
			})
			first := publishDurable(t, a.client, "first")
			testwait.Receive(t, "pod-a to have the first message in hand", inHand)
			publishDurable(t, a.client, "second")
			publishDurable(t, a.client, "third")
			waitFor(t, "pod-a to have all three messages", func() bool { return a.unsettledCount() == 3 })

			dropListenerState(t, a.lease.bucket())
			if known {
				remakeListenerState(t, a.lease.bucket())
			} else {
				b = startReceiverRig(t, uri, machineID, "pod-b", handle, testReceiveTiming(), patientLeaseTiming())
			}
			waitFor(t, "pod-a to stop receiving", func() bool { return a.receiver.report().State == receiveStandby })
			b.awaitState(t, receiveActive, 15*time.Second)
			publishDurable(t, b.client, "fourth")
			progress := func() int {
				return len(slices.DeleteFunc(acks.of(a.consumer, first), func(answer ackRecord) bool { return answer.answer != "+WPI" }))
			}
			pastAckWait := progress() + int(consumerAckWait/inProgressEvery) + 1
			testwait.WithinPolling(t, 2*consumerAckWait, testwait.Poll, "the ended handler to send progress for its in-hand message past an ack wait", func() bool {
				return progress() >= pastAckWait
			})
			finishFirst()
			if answer := acks.answer(t, a.consumer, first, 1); !answer.acknowledged() {
				t.Fatalf("the ended handler answered its in-hand message %s, want an ACK", answer)
			}
			var got []string
			for range 3 {
				got = append(got, awaitReceived(t, received, 2*consumerAckWait+5*time.Second, "pod-b's next message").data)
			}
			if want := []string{"second", "third", "fourth"}; !slices.Equal(got, want) {
				t.Fatalf("pod-b handled %v, want %v: the messages pod-a left come first", got, want)
			}
		})
	}

	t.Run("a fresh pod after a bucket remake waits for the old holder to unsubscribe", func(t *testing.T) {
		r := newRemadeLeaseBucketRig(t)
		publishDurable(t, r.old.client, "while both pods hold the lease")
		if got := awaitReceived(t, r.oldReceived, 10*time.Second, "the old holder during the lease overlap"); got.data != "while both pods hold the lease" {
			t.Fatalf("the old holder delivered %q during the overlap", got.data)
		}
		if r.next.receiver.report().State == receiveActive {
			got := awaitReceived(t, r.nextReceived, 10*time.Second, "the new pod while the old holder is subscribed")
			t.Fatalf("the new pod delivered %q before the old holder unsubscribed", got.data)
		}
		select {
		case got := <-r.nextReceived:
			t.Fatalf("the new pod delivered %q before the old holder unsubscribed", got.data)
		default:
		}
		if r.nextRelays.owned.Load() {
			t.Fatal("the new pod owns session relays while the old holder is still subscribed")
		}

		r.pauseBeforeUnsubscribe(t)
		select {
		case got := <-r.nextReceived:
			t.Fatalf("the new pod delivered %q while the old holder's unsubscribe was held", got.data)
		default:
		}
		if r.nextRelays.owned.Load() {
			t.Fatal("the new pod owns session relays before the old holder's unsubscribe is allowed")
		}
		r.recoverAfterUnsubscribe(t)
	})

	t.Run("an old holder after a bucket remake gives up session relays before unsubscribe", func(t *testing.T) {
		r := newRemadeLeaseBucketRig(t)
		r.pauseBeforeUnsubscribe(t)
		if r.oldRelays.owned.Load() {
			t.Error("the old holder still owns session relays before its subscription is unsubscribed")
		}
		r.recoverAfterUnsubscribe(t)
	})
}

func TestAReceiverWhoseConnectionIsReplacedDuringItsStartTakesTheLease(t *testing.T) {
	handle, received := recordingHandler()
	rig := newReceiverRig(t, testnats.URL(t), "replaced-before-start", "pod-a", handle, testReceiveTiming(), patientLeaseTiming())
	closed := rig.client.Connection()
	closed.Close()
	waitFor(t, "the client to replace its closed connection", func() bool {
		connected := rig.client.ConnectedConn()
		return connected != nil && connected != closed
	})
	if rig.receiver.receiveUp() {
		t.Fatal("the receiver reports its replaced connection usable before Start observes the replacement")
	}
	rig.lease.Start(context.Background(), rig.receiver.receiveUp)
	rig.receiver.Start(nil)
	rig.awaitState(t, receiveActive, 10*time.Second)
	if rig.receiver.clientConn.Load() != rig.client.ConnectedConn() {
		t.Fatal("the receiver kept the connection the client replaced")
	}
	publishDurable(t, rig.client, "on the replacement")
	if got := awaitReceived(t, received, 5*time.Second, "the receiver on its replacement connection"); got.data != "on the replacement" {
		t.Fatalf("received %q, want the message published on the replacement", got.data)
	}
}
