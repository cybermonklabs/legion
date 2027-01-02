package main

import (
	"context"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/logging"
	"github.com/cybermonklabs/legion/internal/testkit/cmdtest"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

// /healthz's lease field names the bucket the grant lacks, the listener state bucket: the wire
// package spells it out, since it imports no bus.
func TestTheLeaseUnavailableAnswerNamesTheListenerStateBucket(t *testing.T) {
	t.Parallel()
	if want := "unavailable: missing NATS grant for KV bucket " + bus.ListenerStateBucket; listenerwire.LeaseUnavailable != want {
		t.Fatalf("listenerwire.LeaseUnavailable = %q, want %q", listenerwire.LeaseUnavailable, want)
	}
}

const receiveTestSubject = "notifications.github.acme.widgets.push.branch.main"

func testReceiveTiming() receiveConfig {
	production := productionReceiveConfig()
	return receiveConfig{
		settlePoll:        50 * time.Millisecond,
		settleCap:         production.settleCap,
		handBackSettleCap: production.handBackSettleCap,
		durablePoll:       50 * time.Millisecond,
		moveRetry:         300 * time.Millisecond,
		alarmAfter:        time.Hour,
		alarmEvery:        time.Hour,
		inProgressEvery:   inProgressEvery,
		inflightGrace:     300 * time.Millisecond,
		handBackDelay:     handBackDelay,
		lingerPoll:        50 * time.Millisecond,
		lingerMax:         lingerMax,
		lingerUntaken:     250 * time.Millisecond,
		handBackRead:      handBackReadWait,
	}
}

func handBackTiming() receiveConfig {
	timing := testReceiveTiming()
	timing.lingerUntaken = lingerUntaken
	return timing
}

func testLeaseTiming() leaseConfig {
	return leaseConfig{renewEvery: 100 * time.Millisecond, ttl: 600 * time.Millisecond, margin: 200 * time.Millisecond, standbyPoll: 50 * time.Millisecond, receiveLost: 300 * time.Millisecond}
}

func patientLeaseTiming() leaseConfig {
	return leaseConfig{renewEvery: 500 * time.Millisecond, ttl: 3 * time.Second, margin: time.Second, standbyPoll: 50 * time.Millisecond, receiveLost: 300 * time.Millisecond}
}

type receivedMessage struct {
	data      string
	delivered uint64
	at        time.Time
}

type receiverRig struct {
	client      *bus.Client
	lease       *lease
	receiver    *durableReceiver
	logs        *cmdtest.LockedBuffer
	consumer    string
	earlierHook atomic.Pointer[func(*natsgo.Conn) error]
}

func (rig *receiverRig) hookBeforeTheReceivers(hook func(*natsgo.Conn) error) {
	rig.earlierHook.Store(&hook)
}

func newReceiverRig(t *testing.T, uri, machineID, instance string, handle durableHandler, timing receiveConfig, leaseTiming leaseConfig, options ...bus.ConnectOption) *receiverRig {
	t.Helper()
	return newReceiverRigVia(t, uri, uri, machineID, instance, handle, timing, leaseTiming, options...)
}

func newReceiverRigVia(t *testing.T, busURI, stateURI, machineID, instance string, handle durableHandler, timing receiveConfig, leaseTiming leaseConfig, options ...bus.ConnectOption) *receiverRig {
	t.Helper()
	return newReceiverRigAs(t, busURI, stateURI, "", machineID, instance, handle, timing, leaseTiming, options...)
}

func newReceiverRigAs(t *testing.T, busURI, stateURI, seed, machineID, instance string, handle durableHandler, timing receiveConfig, leaseTiming leaseConfig, extra ...bus.ConnectOption) *receiverRig {
	t.Helper()
	options := append([]bus.ConnectOption{bus.WithReplicas(1), bus.WithName("receive-test " + instance)}, extra...)
	var stateConn *natsgo.Conn
	if seed == "" {
		stateConn = testnats.Connect(t, stateURI, natsgo.Name("receive-test-lease "+instance))
	} else {
		environment := func(name string) (string, bool) {
			if name == "NATS_NKEY_SEED" {
				return seed, true
			}
			return "", false
		}
		options = append(options, bus.WithEnvironment(environment))
		conn, err := bus.Dial("receive-test-lease "+instance, []string{stateURI}, environment)
		if err != nil {
			t.Fatalf("connect the lease of %s: %v", instance, err)
		}
		stateConn = conn
	}
	client, err := bus.ConnectOwningStream([]string{busURI}, options...)
	if err != nil {
		stateConn.Close()
		t.Fatalf("connect %s: %v", instance, err)
	}
	kv, err := openListenerState(t.Context(), stateConn, 1, listenerStateRequestWait)
	if err != nil {
		t.Fatalf("open the listener state bucket for %s: %v", instance, err)
	}
	logs := &cmdtest.LockedBuffer{}
	logger := logging.NewWithWriter(machineID, logs, logging.WithLevel(slog.LevelDebug))
	rig := &receiverRig{
		client:   client,
		lease:    newLease(kv, machineID, instance, leaseTiming, time.Now, logger, nil),
		logs:     logs,
		consumer: bus.ListenerDurable(machineID),
	}
	client.AddReconnectHook(func(_ context.Context, conn *natsgo.Conn) error {
		if earlier := rig.earlierHook.Load(); earlier != nil {
			return (*earlier)(conn)
		}
		return nil
	})
	rig.receiver = newDurableReceiver(durableReceiverOptions{
		client:    client,
		consumer:  rig.consumer,
		undecided: newUndecidedMessages(&firstReadiness{}),
		handle:    handle,
		refused:   func(err error) { t.Errorf("%s refused the durable: %v", instance, err) },
		logger:    logger,
		timing:    timing,
	}, rig.lease)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		rig.receiver.Stop(ctx)
		client.Close()
		stateConn.Close()
		if t.Failed() {
			t.Logf("%s log:\n%s", instance, logs.String())
		}
	})
	return rig
}

func startReceiverRig(t *testing.T, uri, machineID, instance string, handle durableHandler, timing receiveConfig, leaseTiming leaseConfig, options ...bus.ConnectOption) *receiverRig {
	t.Helper()
	rig := newReceiverRig(t, uri, machineID, instance, handle, timing, leaseTiming, options...)
	rig.lease.Start(context.Background(), nil)
	rig.receiver.Start(nil)
	return rig
}

// startReceiverRigOnHeldLeaseClock is startReceiverRig with the lease reading a clock held still,
// so the term it takes never lapses between renewals however late a loaded runner sends them. It
// is for a row whose subject is not the lease's timing: its renewals still write the record, and
// the row waits on what the server and the receive loop do under the term.
func startReceiverRigOnHeldLeaseClock(t *testing.T, uri, machineID, instance string, handle durableHandler, timing receiveConfig, leaseTiming leaseConfig, options ...bus.ConnectOption) *receiverRig {
	t.Helper()
	rig := newReceiverRig(t, uri, machineID, instance, handle, timing, leaseTiming, options...)
	rig.lease.now = clocktest.New(time.Now()).Now
	rig.lease.Start(context.Background(), nil)
	rig.receiver.Start(nil)
	return rig
}

// startReceiverRigTakingAnExpiredRecord is startReceiverRigOnHeldLeaseClock for a pod that must
// find a dead holder's record expired before it holds the lease. Its lease clock moves once, by the
// lease's TTL, after the pod has read that record (the read that names its holder also noted when
// it saw it), so the poll after the move takes the record; the clock is held from then on. The take
// and the renewals of its term read one instant, so the term never lapses: a take whose write
// overran the validity on a loaded runner lapsed at once, and the resumed term settled anew. The
// dead holder's record must not change while the pod reads it.
func startReceiverRigTakingAnExpiredRecord(t *testing.T, uri, machineID, instance string, handle durableHandler, timing receiveConfig, leaseTiming leaseConfig) *receiverRig {
	t.Helper()
	rig := newReceiverRig(t, uri, machineID, instance, handle, timing, leaseTiming)
	leaseClock := clocktest.New(time.Now())
	rig.lease.now = leaseClock.Now
	rig.lease.Start(context.Background(), nil)
	rig.receiver.Start(nil)
	waitFor(t, instance+" to read the dead holder's record", func() bool { return rig.lease.Status().ActiveInstance != "" })
	leaseClock.Advance(leaseTiming.ttl)
	waitFor(t, instance+" to take the expired record", rig.lease.Holding)
	return rig
}

func (rig *receiverRig) awaitLeaseReads(t *testing.T, what string) {
	t.Helper()
	leaseConn := rig.lease.bucket().Conn()
	sent := leaseConn.Stats().OutMsgs
	waitFor(t, what, func() bool { return leaseConn.Stats().OutMsgs >= sent+3 })
}

func (rig *receiverRig) takeExpiredRecord(t *testing.T, leaseClock *clocktest.Fake, what string) {
	t.Helper()
	sighted := func() (rev uint64, holding bool) {
		rig.lease.mu.Lock()
		defer rig.lease.mu.Unlock()
		return rig.lease.seen.rev, rig.lease.holdingLocked()
	}
	var timed uint64
	waitFor(t, what, func() bool {
		rev, holding := sighted()
		if !holding && rev != timed {
			rig.awaitLeaseReads(t, what+": the reads before its clock moves")
			timed, _ = sighted()
			leaseClock.Advance(rig.lease.cfg.ttl)
		}
		return holding
	})
}

func (rig *receiverRig) awaitState(t *testing.T, state receiveState, within time.Duration) time.Time {
	t.Helper()
	testwait.WithinPolling(t, within, 50*time.Millisecond, "the receive loop to be "+state.String(), func() bool { return rig.receiver.report().State == state })
	return time.Now()
}

func deliveredLast(t *testing.T, client *bus.Client, consumer string) time.Time {
	t.Helper()
	info, err := client.JS().ConsumerInfo(bus.Stream, consumer)
	if err != nil {
		t.Fatalf("consumer info for %s: %v", consumer, err)
	}
	if info.Delivered.Last == nil {
		t.Fatalf("the consumer %s records no last delivery (delivered %d), want the time it delivered", consumer, info.Delivered.Consumer)
	}
	return *info.Delivered.Last
}

func recordingHandler() (durableHandler, <-chan receivedMessage) {
	received := make(chan receivedMessage, 64)
	return func(ctx context.Context, msg *natsgo.Msg) {
		received <- describeReceived(msg)
		deliveryMessage{mode: durableDelivery, msg: msg, ctx: ctx}.finalize(false)
	}, received
}

func describeReceived(msg *natsgo.Msg) receivedMessage {
	message := receivedMessage{data: string(msg.Data), at: time.Now()}
	if meta, err := msg.Metadata(); err == nil {
		message.delivered = meta.NumDelivered
	}
	return message
}

func publishDurable(t *testing.T, client *bus.Client, data string) uint64 {
	t.Helper()
	ack, err := client.JS().Publish(receiveTestSubject, []byte(data), natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("publish %q: %v", data, err)
	}
	return ack.Sequence
}

func awaitReceived(t *testing.T, received <-chan receivedMessage, within time.Duration, what string) receivedMessage {
	t.Helper()
	select {
	case message := <-received:
		return message
	case <-time.After(within):
		t.Fatalf("%s: nothing received within %s", what, within)
		return receivedMessage{}
	}
}

func awaitReceivedPastHandBacks(t *testing.T, received <-chan receivedMessage, data string, within time.Duration, what string) {
	t.Helper()
	for awaitReceived(t, received, within, what+", for "+data).data != data {
	}
}

func noneReceived(t *testing.T, received <-chan receivedMessage, within time.Duration, what string) {
	t.Helper()
	select {
	case message := <-received:
		t.Fatalf("%s: received %q (delivery %d)", what, message.data, message.delivered)
	case <-time.After(within):
	}
}

func subscribeListenerDurable(client *bus.Client, consumer string, handler natsgo.MsgHandler) (*natsgo.Subscription, error) {
	info, _, err := attemptListenerDurable(context.Background(), client, consumer, durableReceivable, nil, "")
	if err != nil {
		return nil, err
	}
	return client.Conn.Subscribe(info.Config.DeliverSubject, handler)
}

func putLeaseRecord(t *testing.T, uri, machineID, record string) uint64 {
	t.Helper()
	conn := testnats.Connect(t, uri)
	defer conn.Close()
	kv, err := openListenerState(t.Context(), conn, 1, listenerStateRequestWait)
	if err != nil {
		t.Fatalf("open the listener state bucket: %v", err)
	}
	return putMachineLease(t, kv, machineID, record)
}

// A pod that is subscribed to the durable's deliver subject without holding the lease (the
// window before its unsubscribe lands, or a subscription nats.go sent again after a reconnect in
// place) drops what it receives with no ack and no NAK, so the durable redelivers it after its ack
// wait to the pod that holds the lease then.
func TestADurableMessageReceivedWithoutTheLeaseIsDroppedAndRedeliveredToTheHolder(t *testing.T) {
	uri := testnats.URL(t)
	const machineID = "box-stray"
	var strayHandled atomic.Int32
	stray := newReceiverRig(t, uri, machineID, "pod-stray", func(_ context.Context, msg *natsgo.Msg) {
		strayHandled.Add(1)
		_ = msg.Ack()
	}, testReceiveTiming(), testLeaseTiming())
	info, _, err := attemptListenerDurable(context.Background(), stray.client, stray.consumer, durableReceivable, nil, "")
	if err != nil {
		t.Fatalf("create the durable: %v", err)
	}
	if err := stray.receiver.begin(t.Context(), info.Config.DeliverSubject, 0, 0, nil); err != nil {
		t.Fatalf("subscribe the stray pod: %v", err)
	}

	published := time.Now()
	publishDurable(t, stray.client, "dropped")
	waitFor(t, "the durable to deliver the message to the stray pod", func() bool {
		info, err := stray.client.JS().ConsumerInfo(bus.Stream, stray.consumer)
		return err == nil && info.NumAckPending == 1 && info.NumPending == 0
	})
	var observed *natsgo.ConsumerInfo
	if testwait.Holds(time.Second, 50*time.Millisecond, func() bool {
		var err error
		observed, err = stray.client.JS().ConsumerInfo(bus.Stream, stray.consumer)
		if err != nil {
			t.Fatalf("consumer info: %v", err)
		}
		return observed.NumAckPending != 1 || observed.NumRedelivered != 0 || observed.Delivered.Consumer != 1 || strayHandled.Load() != 0
	}) {
		t.Fatalf("after the stray pod received the message: ack pending %d, redelivered %d, delivered %d, handler calls %d; want it held unacked, delivered once and not handled",
			observed.NumAckPending, observed.NumRedelivered, observed.Delivered.Consumer, strayHandled.Load())
	}
	strayDelivered := deliveredLast(t, stray.client, stray.consumer)
	stray.receiver.end(context.Background())

	handle, received := recordingHandler()
	holder := startReceiverRigOnHeldLeaseClock(t, uri, machineID, "pod-holder", handle, testReceiveTiming(), testLeaseTiming())
	message := awaitReceived(t, received, 15*time.Second, "the holder")
	if message.data != "dropped" || message.delivered != 2 {
		t.Fatalf("the holder received %q as delivery %d, want the dropped message's redelivery (delivery 2)", message.data, message.delivered)
	}
	if held := deliveredLast(t, holder.client, holder.consumer).Sub(strayDelivered); held < consumerAckWait {
		t.Fatalf("the durable redelivered the dropped message %s after it first delivered it, want the whole %s ack wait: the holder must not receive it sooner",
			held, consumerAckWait)
	}
	if after := message.at.Sub(published); after > consumerAckWait+5*time.Second {
		t.Fatalf("the holder received the dropped message %s after its publish, want the redelivery once the %s ack wait ran out", after, consumerAckWait)
	}
	if got := strayHandled.Load(); got != 0 {
		t.Fatalf("the pod without the lease handled %d messages, want none", got)
	}
}

// The holder keeps every message it has received alive with InProgress, the one in hand and the
// ones queued behind it, so a delivery that takes longer than the 6 s ack wait is not redelivered
// while it runs, and neither is anything queued behind it.
func TestInProgressKeepsTheHoldersMessagesPastTheAckWait(t *testing.T) {
	uri := testnats.URL(t)
	handling, release := context.WithCancel(context.Background())
	defer release()
	inHand := make(chan struct{})
	received := make(chan receivedMessage, 64)
	var calls atomic.Int32
	rig := startReceiverRigOnHeldLeaseClock(t, uri, "box-slow", "pod-a", func(_ context.Context, msg *natsgo.Msg) {
		if calls.Add(1) == 1 {
			close(inHand)
			<-handling.Done()
		}
		received <- describeReceived(msg)
		_ = msg.Ack()
	}, testReceiveTiming(), testLeaseTiming())
	rig.awaitState(t, receiveActive, 10*time.Second)

	publishDurable(t, rig.client, "in hand")
	publishDurable(t, rig.client, "queued")
	select {
	case <-inHand:
	case <-time.After(5 * time.Second):
		t.Fatal("the first message never reached the handler")
	}
	awaitDurable(t, rig.client, rig.consumer, "both messages to be outstanding behind the blocked handler", func(info *natsgo.ConsumerInfo) bool {
		return info.NumAckPending == 2 && info.NumPending == 0
	})
	var observed *natsgo.ConsumerInfo
	if testwait.Holds(consumerAckWait+3*time.Second, 50*time.Millisecond, func() bool {
		var err error
		observed, err = rig.client.JS().ConsumerInfo(bus.Stream, rig.consumer)
		if err != nil {
			t.Fatalf("consumer info while the handler is blocked: %v", err)
		}
		return observed.NumAckPending != 2 || observed.NumRedelivered != 0 || observed.Delivered.Consumer != 2 || calls.Load() != 1
	}) {
		t.Fatalf("while the handler was blocked: ack pending %d, redelivered %d, delivered %d, handler calls %d; want two messages held unacked, each delivered once, with one handler call",
			observed.NumAckPending, observed.NumRedelivered, observed.Delivered.Consumer, calls.Load())
	}
	release()

	for _, want := range []string{"in hand", "queued"} {
		message := awaitReceived(t, received, 5*time.Second, want)
		if message.data != want || message.delivered != 1 {
			t.Fatalf("received %q as delivery %d, want %q delivered once", message.data, message.delivered, want)
		}
	}
	noneReceived(t, received, 2*time.Second, "after both messages were acked")
	if got := calls.Load(); got != 2 {
		t.Fatalf("the handler ran %d times, want 2", got)
	}
}
