package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const signalAnswerWithin = 100 * time.Millisecond

const receiverLockHeldFor = 2 * time.Second

const leaseRoundWithin = receiverLockHeldFor / 2

// The delivery lease reads this pod's receiving through durableReceiver.receiveUp from its own
// loop (lease.Start, lease.receiveDown), the loop that renews the record and releases
// it once the receive connection has been down for receiveLost. Neither the signal nor that loop
// may wait on the receive connection: nats.go holds its connection's lock across every reconnect
// dial and the connect init after it, which a route that drops the pod's packets leaves hanging
// for the connect timeout, and durableReceiver.begin holds the receiver's lock across the
// subscribe that waits for that same lock. It catches a signal that reads bus.Client.Connected,
// which reads nats.Conn.Status, and takes the receiver's lock: the lease loop then stalls for as
// long as each dial hangs, its renewals lapse instead of its release landing, and a standby takes
// the expired record seconds later.
func TestTheReceiveSignalAnswersWhileTheReceiveConnectionsLocksAreHeld(t *testing.T) {
	// Not parallel: each signal read must answer within 100 ms, and each lease round within 1 s.
	uri := testnats.URL(t)
	relay := startListenerRelay(t, uri)
	handle, _ := recordingHandler()
	const machineID = "box-signal"
	rig := newReceiverRigVia(t, relay.relayed, uri, machineID, "pod-a", handle, testReceiveTiming(), testLeaseTiming())
	setReceiveSignal(rig.lease, rig.receiver.receiveUp)
	info, err := ensureListenerDurable(context.Background(), rig.client, rig.consumer)
	if err != nil {
		t.Fatalf("create the durable: %v", err)
	}
	subject := info.Config.DeliverSubject
	rig.lease.step()
	if !rig.lease.Holding() {
		t.Fatal("pod-a did not take the lease")
	}
	term := rig.lease.Status().Term
	if err := rig.receiver.begin(context.Background(), subject, 0, term); err != nil {
		t.Fatalf("subscribe to the durable's deliver subject: %v", err)
	}
	if !rig.receiver.receiveUp() {
		t.Fatal("the receive signal reads down while the pod receives over a healthy connection")
	}

	t.Cleanup(relay.freeze())
	relay.drop()
	awaitHeldConnectionLock(t, rig.client.Conn)
	holdReceiverLockAcrossASubscribe(t, rig)

	down := awaitSignalDown(t, rig.receiver)
	t.Logf("the signal read down %s after the cut, with both locks held", down.Round(time.Millisecond))

	if !testwait.Holds(5*time.Second, 20*time.Millisecond, func() bool {
		round := time.Now()
		rig.lease.step()
		if took := time.Since(round); took > leaseRoundWithin {
			t.Fatalf("a round of the lease took %s while the receive connection's locks were held, want it within %s", took, leaseRoundWithin)
		}
		return !rig.lease.Holding()
	}) {
		t.Fatalf("the holder never released the lease with its receive connection down; its lines:\n%s", rig.logs.String())
	}
	const line = "listener lease released: the receive connection is down"
	if !strings.Contains(rig.logs.String(), line) {
		t.Fatalf("the holder let the lease go without the line %q:\n%s", line, rig.logs.String())
	}
}

func awaitSignalDown(t *testing.T, receiver *durableReceiver) time.Duration {
	t.Helper()
	start := time.Now()
	if !testwait.Holds(10*time.Second, testwait.Poll, func() bool {
		read := time.Now()
		up := receiver.receiveUp()
		if took := time.Since(read); took > signalAnswerWithin {
			t.Fatalf("the receive signal took %s to answer while the receive connection's locks were held, want it within %s", took, signalAnswerWithin)
		}
		return !up
	}) {
		t.Fatal("the receive signal never read down while the pod's receive connection was cut")
	}
	return time.Since(start)
}

func holdReceiverLockAcrossASubscribe(t *testing.T, rig *receiverRig) {
	t.Helper()
	held := make(chan struct{})
	go func() {
		rig.receiver.mu.Lock()
		defer rig.receiver.mu.Unlock()
		close(held)
		subscribed := make(chan struct{})
		go func() {
			defer close(subscribed)
			sub, err := rig.client.Conn.Subscribe(rig.consumer+".signal-row", func(*natsgo.Msg) {})
			if err == nil {
				_ = sub.Unsubscribe()
			}
		}()
		select {
		case <-subscribed:
		case <-time.After(receiverLockHeldFor):
		}
	}()
	<-held
}

func awaitHeldConnectionLock(t *testing.T, conn *natsgo.Conn) {
	t.Helper()
	awaitHeldLock(t, "nats.go never held the connection's lock across a hanging reconnect dial", func() { _ = conn.Status() })
}

func awaitHeldLock(t *testing.T, complaint string, read func()) {
	t.Helper()
	if !testwait.Holds(30*time.Second, testwait.Poll, func() bool {
		done := make(chan struct{})
		go func() {
			defer close(done)
			read()
		}()
		timer := time.NewTimer(signalAnswerWithin)
		defer timer.Stop()
		select {
		case <-done:
			return false
		case <-timer.C:
			return true
		}
	}) {
		t.Fatal(complaint)
	}
}

// The signal reads the bus client's installed, connected connection itself, and requires the
// receive loop's own copy and the term's subscription to name it. A run of the reconnect hooks
// stops at the first hook that fails (bus.Client.runReconnectHooks) and main registers the KV
// rewatch hook ahead of the receiver's (durableReceiver.reconnected), so a rewatch that keeps
// failing leaves the receiver's copy and the term's subscription both naming the connection the
// client has replaced. A signal that compared those two would find them the same closed
// connection and read up, so the holder would go on renewing a lease it received nothing on while
// /healthz answered 503; and once it released, a pod with no term left would read up and take
// the lease back, only to subscribe on the closed connection.
func TestAReplacedConnectionBehindAFailingHookReadsDownAndReleasesTheLease(t *testing.T) {
	// Not parallel: the release must come within 2 s past the round it falls due in.
	uri := testnats.URL(t)
	const machineID = "box-replaced-behind-a-failing-hook"
	handle, _ := recordingHandler()
	leaseTiming := testLeaseTiming()
	leaseTiming.receiveLost = leaseReceiveLost
	rig := newReceiverRig(t, uri, machineID, "pod-a", handle, testReceiveTiming(), leaseTiming)
	rig.lease.Start(context.Background(), rig.receiver.receiveUp)
	rig.receiver.Start(nil)
	rig.awaitState(t, receiveActive, 10*time.Second)
	if !rig.lease.Holding() {
		t.Fatal("pod-a does not hold the lease it subscribed under")
	}

	rig.hookBeforeTheReceivers(func(*natsgo.Conn) error {
		return errors.New("rewatch interest cache: nats: no responders available for request")
	})
	closed := rig.client.ConnectedConn()
	cut := time.Now()
	closed.Close()
	waitFor(t, "the client to install a connection in place of the closed one", func() bool {
		installed := rig.client.ConnectedConn()
		return installed != nil && installed != closed
	})
	if rig.receiver.receiveUp() {
		t.Fatalf("the receive signal reads up %s after the client replaced the connection the term is subscribed on:\n%s",
			time.Since(cut).Round(time.Millisecond), rig.logs.String())
	}

	within := leaseTiming.receiveLost + leaseTiming.renewEvery + 2*time.Second
	released := rig.logRecord(t, "listener lease released: the receive connection is down", within)
	if took := time.Since(cut); took > within {
		t.Fatalf("the holder released %s after the cut, want it within %s", took.Round(time.Millisecond), within)
	}
	if down, ok := released["down_ms"].(float64); !ok || down < float64(leaseTiming.receiveLost.Milliseconds()) {
		t.Fatalf("the release names down_ms %v, want at least the %s bound", released["down_ms"], leaseTiming.receiveLost)
	}
	if rig.lease.Holding() {
		t.Fatal("pod-a still holds the lease it released")
	}

	var held, up bool
	if testwait.Holds(10*leaseTiming.standbyPoll, leaseTiming.standbyPoll/2, func() bool {
		held, up = rig.lease.Holding(), rig.receiver.receiveUp()
		return held || up
	}) {
		t.Fatalf("pod-a reads its receive signal up (%v) or holds the lease again (%v) while its receive loop names the connection the client replaced:\n%s",
			up, held, rig.logs.String())
	}
}
