package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type firstReleaseFails struct {
	jetstream.KeyValue
	failed atomic.Bool
}

func (k *firstReleaseFails) Update(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	if record, err := decodeLeaseRecord(value); err == nil && record.Released && k.failed.CompareAndSwap(false, true) {
		return 0, natsgo.ErrTimeout
	}
	return k.KeyValue.Update(ctx, key, value, last)
}

type heldLeaveRelease struct {
	jetstream.KeyValue
	first    atomic.Bool
	released chan leaseRecord
	proceed  <-chan struct{}
}

func (k *heldLeaveRelease) Update(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	revision, err := k.KeyValue.Update(ctx, key, value, last)
	if record, decodeErr := decodeLeaseRecord(value); err == nil && decodeErr == nil && record.Released && k.first.CompareAndSwap(false, true) {
		k.released <- record
		<-k.proceed
	}
	return revision, err
}

func TestACompletedDrainClearsSubscriptionEvidenceDespiteAnUnansweredReadOrLateRelease(t *testing.T) {
	for _, fault := range []string{"the durable read uses its budget", "the first release fails"} {
		t.Run(fault, func(t *testing.T) {
			uri := testnats.URL(t)
			hold := testnats.StartReplyHold(t, uri)
			handle, _ := recordingHandler()
			rig := newReceiverRigVia(t, hold.URL(), uri, "drain-review", "stopping", handle, testReceiveTiming(), patientLeaseTiming())
			rig.lease.now = clocktest.New(time.Now()).Now
			rig.lease.Start(t.Context(), nil)
			rig.receiver.Start(nil)
			rig.awaitState(t, receiveActive, 10*time.Second)
			rig.awaitRecord(t, "subscribed before stop", func(record leaseRecord) bool { return record.Subscribed })
			var held *testnats.HeldReplies
			var release *firstReleaseFails
			if fault == "the durable read uses its budget" {
				held = hold.Hold("$JS.API.CONSUMER.INFO." + bus.Stream + "." + rig.consumer)
			} else {
				kv := rig.lease.bucket()
				release = &firstReleaseFails{KeyValue: kv.WatchHandle()}
				rig.lease.mu.Lock()
				rig.lease.kv = bus.NewKeyValue(kv.Legacy(), release, kv.Streams())
				rig.lease.mu.Unlock()
			}
			started := time.Now()
			stopReceiver(rig)
			if elapsed := time.Since(started); elapsed >= stopHTTPGrace {
				t.Fatalf("stop took %s, want less than %s", elapsed, stopHTTPGrace)
			}
			if held != nil {
				testwait.Receive(t, "the post-drain durable read to be left unanswered", held.Withheld())
			}
			if release != nil && !release.failed.Load() {
				t.Fatal("control: no release failed")
			}
			entry, err := rig.lease.bucket().Get(rig.lease.key)
			if err != nil {
				t.Fatalf("read the stopped pod's lease: %v", err)
			}
			record, err := decodeLeaseRecord(entry.Value())
			if err != nil {
				t.Fatalf("decode the stopped pod's lease: %v", err)
			}
			if !record.Released || record.Subscribed {
				t.Fatalf("a completed drain left this pod subscribed in the released record: %+v", record.leaseFields)
			}
			hold.Release()
		})
	}
}

func TestAnUnboundReceivableReadMakesARetryWaitForANewOldBuildBinding(t *testing.T) {
	const machineID = "second-unbound-read"
	const subject = "refused.review.delivery"
	seed, public := testnats.User(t)
	grant := testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: []string{">"}},
		Subscribe: testnats.GrantRules{Allow: []string{"_INBOX.>", "$KV.>"}},
	}}
	server := testnats.StartGranted(t, grant)
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream()
	if err != nil {
		t.Fatalf("open the old build's JetStream: %v", err)
	}
	handle, received := recordingHandler()
	rig := newReceiverRigAs(t, server.URL(), server.URL(), seed, machineID, "next", handle, testReceiveTiming(), patientLeaseTiming())
	rig.lease.now = clocktest.New(time.Now()).Now
	if _, err := js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable: rig.consumer, DeliverSubject: subject, FilterSubject: consumerFilterAll,
		AckPolicy: natsgo.AckExplicitPolicy, AckWait: consumerAckWait, MaxAckPending: consumerMaxAckPending,
		MaxDeliver: -1, InactiveThreshold: consumerInactiveThreshold,
	}); err != nil {
		t.Fatalf("create the old build's durable: %v", err)
	}
	bind := func() *natsgo.Subscription {
		t.Helper()
		sub, err := admin.Subscribe(subject, func(msg *natsgo.Msg) { _ = msg.Ack() })
		if err != nil {
			t.Fatalf("bind the old build: %v", err)
		}
		if err := admin.Flush(); err != nil {
			t.Fatalf("flush the old build's binding: %v", err)
		}
		awaitPushBound(t, rig.client, rig.consumer, true, "the old build's binding")
		return sub
	}
	old := bind()
	putLeaseRecord(t, server.AdminURL, machineID, `{"holder":"former","boot":"former","acquisition_id":"former","released":true,"subscribed":true}`)
	refused := newPausedLine(t, rig.logs, fmt.Sprintf(`"msg":%q`, durableGrantRefusedLine))
	beside := newPausedLine(t, refused, `"msg":"durable still push-bound by an earlier lease holder; receiving beside it"`)
	rig.receiver.logger = logging.NewWithWriter(machineID, beside)
	rig.lease.Start(t.Context(), nil)
	rig.receiver.Start(nil)
	testwait.Receive(t, "the first preparation to find the earlier binding", beside.reached)
	if err := old.Unsubscribe(); err != nil {
		t.Fatalf("end the earlier binding: %v", err)
	}
	if err := admin.Flush(); err != nil {
		t.Fatalf("flush the earlier unsubscribe: %v", err)
	}
	awaitPushBound(t, rig.client, rig.consumer, false, "the durable to be unbound for its second preparation")
	beside.letGo()
	testwait.Receive(t, "the subscription after the unbound second read to be refused", refused.reached)
	old = bind()
	refused.letGo()
	waitFor(t, "the retry to wait on the new binding or repeat its refused subscription", func() bool {
		return rig.receiver.report().State == receiveAwaitingBinding || strings.Count(rig.logs.String(), durableGrantRefusedLine) >= 2
	})
	if report := rig.receiver.report(); report.State != receiveAwaitingBinding || report.Lease.StaleBinding {
		t.Fatalf("the unbound second read left permission to receive beside the old build: %+v", report)
	}
	publishDurable(t, rig.client, "only for the old build")
	noneReceived(t, received, 200*time.Millisecond, "the waiting new build")
	if err := old.Unsubscribe(); err != nil {
		t.Fatalf("end the old build's new binding: %v", err)
	}
	grant.Grant.Subscribe.Allow = []string{">"}
	server.Regrant(t, grant)
	rig.awaitState(t, receiveActive, 10*time.Second)
	publishDurable(t, rig.client, "after the old build")
	if got := awaitReceived(t, received, 10*time.Second, "delivery after the old build ends"); got.data != "after the old build" {
		t.Fatalf("the new build received %q, want the post-binding message", got.data)
	}
}

func TestAnEndedTermsAcceptedResubscriptionCannotKeepTheDurableBound(t *testing.T) {
	for _, ended := range []bool{false, true} {
		t.Run(fmt.Sprintf("end=%t", ended), func(t *testing.T) {
			uri := testnats.URL(t)
			relay := startListenerRelay(t, uri)
			handle, received := recordingHandler()
			rig := newReceiverRigVia(t, relay.relayed, uri, "ended-accepted-sub", "pod-a", handle, testReceiveTiming(), patientLeaseTiming())
			rig.lease.now = clocktest.New(time.Now()).Now
			rig.lease.Start(t.Context(), nil)
			waitFor(t, "the pod to hold its lease", rig.lease.Holding)
			info, err := rig.receiver.prepare(t.Context(), durableRead, nil)
			if err != nil {
				t.Fatalf("prepare the first receive term: %v", err)
			}
			if err := rig.receiver.begin(t.Context(), info.Config.DeliverSubject, 0, rig.lease.Status().Term, nil); err != nil {
				t.Fatalf("begin the first receive term: %v", err)
			}
			term := rig.term()
			t.Cleanup(func() {
				if rig.term() != nil {
					rig.receiver.end(context.Background())
				}
			})
			rig.receiver.mu.Lock()
			old := term.sub
			term.sub = nil
			rig.receiver.mu.Unlock()
			if err := old.Unsubscribe(); err != nil {
				t.Fatalf("remove the first subscription: %v", err)
			}
			if err := rig.client.Connection().Flush(); err != nil {
				t.Fatalf("flush the first unsubscribe: %v", err)
			}
			judged := make(chan struct{})
			relay.pause("PUB $JS.API.CONSUMER.INFO."+bus.Stream+"."+rig.consumer, 2, func() {
				rig.receiver.leaveDurable(term)
				if ended {
					rig.receiver.end(context.Background())
				}
				close(judged)
			})
			rebound := make(chan error, 1)
			go func() { rebound <- rig.receiver.resubscribe(t.Context()) }()
			testwait.Receive(t, "the accepted replacement to meet the term's leave", judged)
			_ = testwait.Receive(t, "the late resubscription to return", rebound)
			observer := connectStreamOwner(t, uri)
			if !testwait.Holds(3*time.Second, 10*time.Millisecond, func() bool {
				info, err := listenerDurable(t.Context(), observer, rig.consumer)
				return err == nil && info != nil && !info.PushBound
			}) {
				t.Fatal("the ended term left an accepted subscription on the durable")
			}
			if !ended {
				rig.receiver.end(context.Background())
			}
			rig.receiver.Start(nil)
			rig.awaitState(t, receiveActive, 5*time.Second)
			publishDurable(t, observer, "for the next term")
			if got := awaitReceived(t, received, 5*time.Second, "the next term to receive without waiting out its own binding"); got.data != "for the next term" {
				t.Fatalf("the next term received %q", got.data)
			}
		})
	}
}

func TestAStopThatWinsALeaveKeepsNoEvidenceOfTheOldBuildsBinding(t *testing.T) {
	uri := testnats.URL(t)
	handle, _ := recordingHandler()
	rig := newReceiverRig(t, uri, "stop-and-leave", "pod-a", handle, testReceiveTiming(), patientLeaseTiming())
	rig.lease.now = clocktest.New(time.Now()).Now
	rig.lease.Start(t.Context(), nil)
	waitFor(t, "the pod to hold its lease", rig.lease.Holding)
	info, err := rig.receiver.prepare(t.Context(), durableRead, nil)
	if err != nil {
		t.Fatalf("prepare the receive term: %v", err)
	}
	if err := rig.receiver.begin(t.Context(), info.Config.DeliverSubject, 0, rig.lease.Status().Term, nil); err != nil {
		t.Fatalf("begin the receive term: %v", err)
	}
	old := connectReleasedBuild(t, uri, rig.consumer, "")
	if err := old.finishBind(info.Config.DeliverSubject); err != nil {
		t.Fatalf("restore the old build's previously looked-up subscription: %v", err)
	}
	proceed := make(chan struct{})
	release := sync.OnceFunc(func() { close(proceed) })
	defer release()
	kv := rig.lease.bucket()
	held := &heldLeaveRelease{KeyValue: kv.WatchHandle(), released: make(chan leaseRecord, 1), proceed: proceed}
	rig.lease.mu.Lock()
	rig.lease.kv = bus.NewKeyValue(kv.Legacy(), held, kv.Streams())
	rig.lease.mu.Unlock()
	rig.receiver.leaveDurable(rig.term())
	stopping, cancel := context.WithCancel(context.Background())
	cancel()
	ended := make(chan struct{})
	go func() {
		rig.receiver.end(stopping)
		close(ended)
	}()
	record := testwait.Receive(t, "the stop to publish its release before draining", held.released)
	handleNext, received := recordingHandler()
	next := startReceiverRigOnHeldLeaseClock(t, uri, "stop-and-leave", "pod-next", handleNext, testReceiveTiming(), patientLeaseTiming())
	waitFor(t, "the next holder to judge the old build's binding", func() bool {
		state := next.receiver.report().State
		return state == receiveActive || state == receiveAwaitingBinding
	})
	requireEachHandledOnceBy(t, "old", old.handled, received, publishNumbered(t, old.client, "after the stop and leave"))
	if record.Subscribed || record.StaleBinding || !record.Unsettled {
		t.Errorf("the release let the next holder receive beside the old build: %+v", record.leaseFields)
	}
	release()
	testwait.Receive(t, "the stopped term to finish draining", ended)
}

func TestAnOrdinaryClaimFailureUsesTheWholeTakeoverAlarmClock(t *testing.T) {
	uri := testnats.URL(t)
	const machineID = "claim-after-binding"
	old := startReleasedBuild(t, uri, bus.ListenerDurable(machineID), "")
	relay := startListenerRelay(t, uri)
	timing := testReceiveTiming()
	timing.alarmAfter = 4 * time.Second
	handle, received := recordingHandler()
	rig := newReceiverRigVia(t, relay.relayed, uri, machineID, "pod-next", handle, timing, patientLeaseTiming())
	rig.lease.now = clocktest.New(time.Now()).Now
	failed := newPausedLine(t, rig.logs, `"msg":"durable subscribe failed; retrying"`)
	rig.receiver.logger = logging.NewWithWriter(machineID, failed)
	rig.lease.Start(t.Context(), nil)
	rig.receiver.Start(nil)
	rig.awaitState(t, receiveAwaitingBinding, 5*time.Second)
	noneReceived(t, received, 2500*time.Millisecond, "the pod waiting out the old build")
	if alarms := durableAlarms(rig.logs); alarms != 0 {
		t.Fatalf("the binding wait already alarmed %d times before the claim", alarms)
	}
	relay.arm("PUB $JS.API.CONSUMER.CREATE."+bus.Stream+"."+rig.consumer, 1)
	if err := old.binding.Unsubscribe(); err != nil {
		t.Fatalf("end the old build's binding: %v", err)
	}
	if err := old.client.Connection().Flush(); err != nil {
		t.Fatalf("flush the old build's unsubscribe: %v", err)
	}
	testwait.Receive(t, "the claim update to go unanswered", relay.swallowed)
	testwait.Receive(t, "the ordinary claim failure to be logged", failed.reached)
	firstError := time.Now()
	failed.letGo()
	testwait.WithinPolling(t, time.Second, 10*time.Millisecond, "the ordinary error to alarm from the takeover's original start", func() bool {
		return durableAlarms(rig.logs) == 1
	})
	if time.Since(firstError) >= timing.alarmAfter {
		t.Fatal("the claim failure started another complete alarm interval")
	}
	records := durableAlarmRecords(rig.logs)
	last := records[len(records)-1]
	if reason, _ := last["reason"].(string); !strings.Contains(reason, "subscribe") {
		t.Fatalf("the overdue takeover alarm lost the ordinary claim error: %v", last)
	}
}

func TestAReplacedConnectionAcknowledgesQueuedMessagesOnTheCurrentConnection(t *testing.T) {
	for _, queued := range []bool{false, true} {
		t.Run(fmt.Sprintf("queued=%t", queued), func(t *testing.T) {
			t.Parallel()
			const inHand = "in hand before replacement"
			uri := testnats.URL(t)
			entered, released := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(released) })
			defer release()
			handled := make(chan string, 64)
			handle := func(ctx context.Context, msg *natsgo.Msg) {
				if string(msg.Data) == inHand {
					select {
					case <-entered:
					default:
						close(entered)
					}
					<-released
				}
				handled <- string(msg.Data)
				deliveryMessage{mode: durableDelivery, msg: msg, ctx: ctx}.finalize(false)
			}
			rig := startReceiverRigOnHeldLeaseClock(t, uri, fmt.Sprintf("closed-acks-%t", queued), "pod-a", handle, testReceiveTiming(), patientLeaseTiming())
			rig.awaitState(t, receiveActive, 10*time.Second)
			publisher := connectStreamOwner(t, uri)
			publishDurable(t, publisher, inHand)
			testwait.Receive(t, "the first message to enter the handler", entered)
			var messages []string
			if queued {
				messages = publishNumbered(t, publisher, "queued")
			}
			testwait.WithinPolling(t, 10*time.Second, 20*time.Millisecond, "every message to reach the old connection's queue", func() bool {
				return rig.unsettledCount() == 1+len(messages)
			})
			term := rig.term()
			replaceTheReceiveConnection(t, rig, func() {
				awaitPushBound(t, publisher, rig.consumer, false, "the closed connection's binding to end")
			})
			testwait.WithinPolling(t, 10*time.Second, 20*time.Millisecond, "the same term to subscribe on the replacement connection", func() bool {
				report := rig.receiver.report()
				return report.State == receiveActive && report.SubscriptionValid
			})
			if rig.term() != term {
				t.Fatal("the replacement began a new term")
			}
			release()
			if !queued {
				messages = publishNumbered(t, publisher, "after replacement")
			}
			times := map[string]int{}
			limit := time.NewTimer(2 * consumerAckWait)
			defer limit.Stop()
		collect:
			for {
				select {
				case data := <-handled:
					times[data]++
				case <-limit.C:
					break collect
				}
			}
			for _, data := range append(messages, inHand) {
				if times[data] != 1 {
					t.Errorf("handled %q %d times, want once; all deliveries: %v", data, times[data], times)
				}
			}
			info := awaitDurableInfo(t, publisher, rig.consumer, true)
			if info.NumAckPending != 0 {
				t.Errorf("the durable still has %d messages awaiting acknowledgement", info.NumAckPending)
			}
		})
	}
}

func TestAReplacedConnectionHandsQueuedMessagesBackOnTheCurrentConnection(t *testing.T) {
	for _, queued := range []bool{false, true} {
		t.Run(fmt.Sprintf("queued=%t", queued), func(t *testing.T) {
			t.Parallel()
			const inHand = "in hand before replacement"
			uri := testnats.URL(t)
			acks := watchAcks(t, uri)
			entered, released := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(released) })
			defer release()
			handle := func(ctx context.Context, msg *natsgo.Msg) {
				if string(msg.Data) == inHand {
					select {
					case <-entered:
					default:
						close(entered)
					}
					<-released
				}
				deliveryMessage{mode: durableDelivery, msg: msg, ctx: ctx}.finalize(false)
			}
			rig := startReceiverRigOnHeldLeaseClock(t, uri, fmt.Sprintf("closed-handback-%t", queued), "pod-a", handle, testReceiveTiming(), patientLeaseTiming())
			rig.awaitState(t, receiveActive, 10*time.Second)
			old := connectReleasedBuild(t, uri, rig.consumer, "")
			inHandSequence := publishDurable(t, old.client, inHand)
			testwait.Receive(t, "the first message to enter the handler", entered)
			var messages []string
			if queued {
				messages = publishNumbered(t, old.client, "queued")
			}
			testwait.WithinPolling(t, 10*time.Second, 20*time.Millisecond, "every message to reach the old connection's queue", func() bool {
				return rig.unsettledCount() == 1+len(messages)
			})
			replaceTheReceiveConnection(t, rig, func() {
				awaitPushBound(t, old.client, rig.consumer, false, "the closed connection's binding to end")
				if err := old.start(); err != nil {
					t.Fatalf("bind the old build during replacement: %v", err)
				}
			})
			testwait.WithinPolling(t, 10*time.Second, 20*time.Millisecond, "the receiver to leave the old build's durable", func() bool {
				return rig.receiver.report().State != receiveActive
			})
			release()
			messages = append(messages, publishNumbered(t, old.client, "after the old build bound")...)
			came := map[string]bool{}
			limit := time.NewTimer(20 * time.Second)
			defer limit.Stop()
		collect:
			for len(came) < len(messages) {
				select {
				case data := <-old.handled:
					if data == inHand {
						t.Error("the old build received the message the ended term was finishing")
					}
					if slices.Contains(messages, data) {
						came[data] = true
					}
				case <-limit.C:
					break collect
				}
			}
			if len(came) != len(messages) {
				info := awaitDurableInfo(t, old.client, rig.consumer, true)
				t.Fatalf("the old build handled %d of %d messages within 20s; %d remain outstanding under %s AckWait; received: %v",
					len(came), len(messages), info.NumAckPending, info.Config.AckWait, came)
			}
			if answer := acks.answer(t, old.consumer, inHandSequence, 1); !answer.acknowledged() {
				t.Fatalf("the ended handler answered its in-hand message %s, want one ACK", answer)
			}
		})
	}
}

func TestADelayedNakStopsKeepAliveBeforeTheHandlerReturns(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	timing := testReceiveTiming()
	timing.inProgressEvery = 20 * time.Millisecond
	answered, released := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	defer release()
	handle := func(ctx context.Context, msg *natsgo.Msg) {
		deliveryMessage{mode: durableDelivery, msg: msg, ctx: ctx}.retryAfter(30 * time.Second)
		close(answered)
		<-released
	}
	rig := startReceiverRigOnHeldLeaseClock(t, uri, "nak-before-settled", "pod-a", handle, timing, patientLeaseTiming())
	rig.awaitState(t, receiveActive, 10*time.Second)
	observer := testnats.Connect(t, uri)
	t.Cleanup(observer.Close)
	replies := make(chan string, 128)
	if _, err := observer.Subscribe("$JS.ACK.>", func(msg *natsgo.Msg) {
		replies <- string(msg.Data)
	}); err != nil {
		t.Fatalf("observe the durable's answers: %v", err)
	}
	if err := observer.Flush(); err != nil {
		t.Fatalf("flush the answer observer: %v", err)
	}
	publishDurable(t, rig.client, "wait for retry")
	testwait.Receive(t, "the handler to NAK before returning", answered)
	var first string
	for first != `-NAK {"delay":30000000000}` {
		first = testwait.Receive(t, "the delayed NAK to reach the server", replies)
		if first != "+WPI" && first != `-NAK {"delay":30000000000}` {
			t.Fatalf("the handler answered %q, want a 30s delayed NAK", first)
		}
	}
	select {
	case reply := <-replies:
		t.Fatalf("keep-alive answered %q after the delayed NAK while the handler still ran", reply)
	case <-time.After(10 * timing.inProgressEvery):
	}
}

func TestAReplacedConnectionKeepsInHandMessagesAlivePastAckWait(t *testing.T) {
	t.Parallel()
	const inHand = "in hand across replacement"
	uri := testnats.URL(t)
	timing := testReceiveTiming()
	timing.inProgressEvery = 500 * time.Millisecond
	entered, released := make(chan struct{}), make(chan struct{})
	markEntered := sync.OnceFunc(func() { close(entered) })
	release := sync.OnceFunc(func() { close(released) })
	defer release()
	var calls atomic.Int32
	handled := make(chan receivedMessage, 16)
	handle := func(ctx context.Context, msg *natsgo.Msg) {
		if calls.Add(1) == 1 {
			markEntered()
			<-released
		}
		handled <- describeReceived(msg)
		deliveryMessage{mode: durableDelivery, msg: msg, ctx: ctx}.finalize(false)
	}
	rig := startReceiverRigOnHeldLeaseClock(t, uri, "closed-progress", "pod-a", handle, timing, patientLeaseTiming())
	rig.awaitState(t, receiveActive, 10*time.Second)
	publisher := connectStreamOwner(t, uri)
	publishDurable(t, publisher, inHand)
	testwait.Receive(t, "the message to enter the handler", entered)
	term := rig.term()
	replaceTheReceiveConnection(t, rig, func() {
		awaitPushBound(t, publisher, rig.consumer, false, "the closed connection's binding to end")
	})
	testwait.WithinPolling(t, 10*time.Second, 20*time.Millisecond, "the same term to subscribe on the replacement connection", func() bool {
		report := rig.receiver.report()
		return report.State == receiveActive && report.SubscriptionValid
	})
	if rig.term() != term {
		t.Fatal("the replacement began a new term")
	}
	var observed *natsgo.ConsumerInfo
	if testwait.Holds(consumerAckWait+2*time.Second, 50*time.Millisecond, func() bool {
		var err error
		observed, err = publisher.JS().ConsumerInfo(bus.Stream, rig.consumer)
		if err != nil {
			t.Fatalf("consumer info while the handler is blocked after replacement: %v", err)
		}
		return observed.NumAckPending != 1 || observed.NumRedelivered != 0 || observed.Delivered.Consumer != 1 || calls.Load() != 1
	}) {
		t.Fatalf("while the handler was blocked after replacement: ack pending %d, redelivered %d, delivered %d, handler calls %d; want one message held unacked, delivered once, with one handler call",
			observed.NumAckPending, observed.NumRedelivered, observed.Delivered.Consumer, calls.Load())
	}
	release()
	got := awaitReceived(t, handled, 5*time.Second, "the in-hand message to finish after release")
	if got.data != inHand || got.delivered != 1 {
		t.Fatalf("received %q as delivery %d, want %q delivered once", got.data, got.delivered, inHand)
	}
	awaitDurable(t, publisher, rig.consumer, "the acknowledged message to clear from the durable", func(info *natsgo.ConsumerInfo) bool {
		return info.NumAckPending == 0 && info.NumRedelivered == 0 && info.Delivered.Consumer == 1
	})
}
