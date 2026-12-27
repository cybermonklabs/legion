package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// heldProbe is how long a read of a lock may take before awaitHeldLock counts the lock held.
const heldProbe = 100 * time.Millisecond

// The delivery lease reads this pod's receiving through durableReceiver.receiveUp from its own
// loop (lease.Start, lease.receiveDown), the loop that renews the record and releases
// it once the receive connection has been down for receiveLost. Neither the signal nor that loop
// may wait on the receive connection: nats.go holds its connection's lock across every reconnect
// dial and the connect init after it, which a route that drops the pod's packets leaves hanging
// for the connect timeout, and durableReceiver.begin holds the receiver's lock across the
// unsubscribe that waits for that same lock. The row holds the receiver's lock until the lease has
// let go. A read of the signal counts only where nats.go still holds its connection's lock
// heldProbe after the read returned, and a read still waiting signalReadBound into the hold fails
// the row. The lease reads a fake clock the row moves past receiveLost, so no round waits on
// the wall clock. It catches a signal that reads bus.Client.Connected, which reads
// nats.Conn.Status, and takes the receiver's lock: the lease loop then stalls for as long as each
// dial hangs, its renewals lapse instead of its release landing, and a standby takes the expired
// record seconds later.
func TestTheReceiveSignalAnswersWhileTheReceiveConnectionsLocksAreHeld(t *testing.T) {
	// Not parallel: the relay's cut holds nats.go's connection lock for a reconnect dial.
	uri := testnats.URL(t)
	relay := startListenerRelay(t, uri)
	handle, _ := recordingHandler()
	const machineID = "box-signal"
	rig := newReceiverRigVia(t, relay.relayed, uri, machineID, "pod-a", handle, testReceiveTiming(), testLeaseTiming())
	fake := clocktest.New(time.Now())
	rig.lease.now = fake.Now
	setReceiveSignal(rig.lease, rig.receiver.receiveUp)
	info, _, err := attemptListenerDurable(context.Background(), rig.client, rig.consumer, durableReceivable, nil, "")
	if err != nil {
		t.Fatalf("create the durable: %v", err)
	}
	subject := info.Config.DeliverSubject
	rig.lease.step()
	if !rig.lease.Holding() {
		t.Fatal("pod-a did not take the lease")
	}
	term := rig.lease.Status().Term
	if err := rig.receiver.begin(t.Context(), subject, 0, term, nil); err != nil {
		t.Fatalf("subscribe to the durable's deliver subject: %v", err)
	}
	if !rig.receiver.receiveUp() {
		t.Fatal("the receive signal reads down while the pod receives over a healthy connection")
	}

	t.Cleanup(relay.freeze())
	relay.drop()
	awaitHeldConnectionLock(t, rig.client.Conn)
	releaseReceiver := holdReceiverLockAcrossASubscribe(t, rig)
	whileReceiverHeld := func(what string, call func()) {
		t.Helper()
		returned := make(chan struct{})
		go func() {
			defer close(returned)
			call()
		}()
		testwait.Receive(t, what+" to return while the receiver's lock is held", returned)
	}

	const signalReadBound = 5 * heldProbe
	var up, answeredWhileHeld bool
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the receive signal to read down, and to answer once while nats.go holds its connection's lock", func() bool {
		connection := make(chan struct{})
		go func() {
			defer close(connection)
			_ = rig.client.Conn.Status()
		}()
		select {
		case <-connection:
			whileReceiverHeld("a read of the receive signal", func() { up = rig.receiver.receiveUp() })
			return !up && answeredWhileHeld
		case <-time.After(heldProbe):
		}
		read := make(chan struct{})
		go func() {
			defer close(read)
			up = rig.receiver.receiveUp()
		}()
		select {
		case <-read:
		case <-connection:
			testwait.Receive(t, "a read of the receive signal to return while the receiver's lock is held", read)
			return false
		case <-time.After(signalReadBound):
			t.Fatalf("a read of the receive signal still waited after %s while nats.go held its connection's lock", signalReadBound)
		}
		select {
		case <-connection:
		case <-time.After(heldProbe):
			answeredWhileHeld = true
		}
		return !up && answeredWhileHeld
	})
	whileReceiverHeld("a round of the lease that sees the receive connection down", func() { rig.lease.step() })
	fake.Advance(rig.lease.cfg.receiveLost)
	whileReceiverHeld("a round of the lease receiveLost later", func() { rig.lease.step() })
	releaseReceiver()
	if rig.lease.Holding() {
		t.Fatalf("the holder kept the lease with its receive connection down for receiveLost; its lines:\n%s", rig.logs.String())
	}
	const line = "listener lease released: the receive connection is down"
	if !strings.Contains(rig.logs.String(), line) {
		t.Fatalf("the holder let the lease go without the line %q:\n%s", line, rig.logs.String())
	}
}

func holdReceiverLockAcrossASubscribe(t *testing.T, rig *receiverRig) (release func()) {
	t.Helper()
	held, done := make(chan struct{}), make(chan struct{})
	release = sync.OnceFunc(func() { close(done) })
	t.Cleanup(release)
	go func() {
		rig.receiver.mu.Lock()
		defer rig.receiver.mu.Unlock()
		close(held)
		go func() {
			sub, err := rig.client.Conn.Subscribe(rig.consumer+".signal-row", func(*natsgo.Msg) {})
			if err == nil {
				_ = sub.Unsubscribe()
			}
		}()
		<-done
	}()
	<-held
	return release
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
		timer := time.NewTimer(heldProbe)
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

func TestAReplacedConnectionBehindAFailingHookStillDelivers(t *testing.T) {
	for _, row := range []struct {
		name, machineID string
		state           receiveState
	}{
		{name: "during a term that receives", machineID: "box-replaced-receiving", state: receiveActive},
		{name: "with no term", machineID: "box-replaced-no-term", state: receiveStandby},
		{name: "during a term that waits out an old build's binding", machineID: "box-replaced-waiting", state: receiveAwaitingBinding},
	} {
		t.Run(row.name, func(t *testing.T) {
			uri := testnats.URL(t)
			handle, received := recordingHandler()
			leaseTiming := patientLeaseTiming()
			leaseTiming.receiveLost = leaseReceiveLost
			rig := newReceiverRig(t, uri, row.machineID, "pod-a", handle, testReceiveTiming(), leaseTiming)
			endOldBinding := func() {}
			if row.state == receiveAwaitingBinding {
				old, _ := durableHeldElsewhere(t, uri, rig.consumer)
				endOldBinding = old.Close
			}
			if row.state != receiveStandby {
				rig.lease.Start(context.Background(), rig.receiver.receiveUp)
			}
			rig.receiver.Start(nil)
			rig.awaitState(t, row.state, 10*time.Second)
			before := rig.lease.Status()

			errHook := errors.New("rewatch interest cache: nats: no responders available for request")
			closed := rig.client.ConnectedConn()
			var failures atomic.Int32
			rig.hookBeforeTheReceivers(func(conn *natsgo.Conn) error {
				if conn != closed {
					failures.Add(1)
				}
				return errHook
			})
			resumeRepair := func() {}
			if row.state == receiveActive {
				rig.receiver.rebindMu.Lock()
				resumeRepair = sync.OnceFunc(rig.receiver.rebindMu.Unlock)
				defer resumeRepair()
			}
			closed.Close()
			waitFor(t, "the earlier hook to fail on the replacement connection", func() bool { return failures.Load() > 0 })
			replacement := rig.client.ConnectedConn()
			if replacement == nil || replacement == closed {
				t.Fatalf("the client reads connected on %p after its connection %p closed, want a replacement", replacement, closed)
			}

			switch row.state {
			case receiveActive:
				testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the receive loop to name the replacement connection", func() bool { return rig.receiver.clientConn.Load() == replacement })
				if rig.receiver.receiveUp() {
					t.Fatal("the receive signal reads up while the term's subscription is on the connection the client replaced")
				}
				resumeRepair()
			case receiveStandby:
				rig.lease.Start(context.Background(), rig.receiver.receiveUp)
			case receiveAwaitingBinding:
				testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the receive signal to read up on the replacement while the old build's binding stands", rig.receiver.receiveUp)
				if state := rig.receiver.report().State; state != receiveAwaitingBinding {
					t.Fatalf("the receive loop is %s while the old build's binding stands, want it waiting", state)
				}
				endOldBinding()
			}
			testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the durable's subscription to be on the replacement connection", func() bool {
				report := rig.receiver.report()
				return report.State == receiveActive && report.SubscriptionValid && rig.receiver.clientConn.Load() == replacement
			})
			if !rig.receiver.receiveUp() {
				t.Fatal("the receive signal reads down with the durable's subscription on the replacement connection")
			}
			publishDurable(t, rig.client, "after the replacement")
			if got := awaitReceived(t, received, 10*time.Second, "the pod on its replacement connection"); got.data != "after the replacement" {
				t.Fatalf("the pod received %q, want the message published after the replacement", got.data)
			}
			if status := rig.lease.Status(); !status.Holding || before.Holding && status.Term != before.Term {
				t.Fatalf("the lease after the delivery = %+v, want it held, in the term from before the replacement if there was one (%+v)", status, before)
			}

			failed := failures.Load()
			waitFor(t, "the earlier hook to fail again after the delivery", func() bool { return failures.Load() > failed })
			if _, err := rig.client.HookStall(); !errors.Is(err, errHook) {
				t.Fatalf("the client's last hook failure = %v, want the earlier hook's", err)
			}
		})
	}
}

func TestARefusedResubscriptionKeepsTheLeaseUntilTheGrantReturns(t *testing.T) {
	const subject = "refused.rebind.delivery"
	seed, public := testnats.User(t)
	allowed := testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: []string{">"}},
		Subscribe: testnats.GrantRules{Allow: []string{">"}},
	}}
	server := testnats.StartGranted(t, allowed)
	handle, received := recordingHandler()
	leaseTiming := patientLeaseTiming()
	leaseTiming.receiveLost = leaseReceiveLost
	rig := newReceiverRigAs(t, server.URL(), server.URL(), seed, "box-refused-rebind", "pod-a", handle, testReceiveTiming(), leaseTiming)
	config := natsgo.ConsumerConfig{Durable: rig.consumer, DeliverSubject: subject}
	applyListenerConsumerPolicy(&config)
	if _, err := rig.client.JS().AddConsumer(bus.Stream, &config); err != nil {
		t.Fatalf("create the durable: %v", err)
	}
	deps := openHealthzDeps(t, rig.client, rig.receiver)
	hookListenerKVWatchers(rig.client, deps.caches)
	subscribeRoleLane(t, rig.client)
	deps.roleLane = rig.client
	get := healthzOver(deps)
	rig.lease.Start(context.Background(), rig.receiver.receiveUp)
	rig.receiver.Start(nil)
	rig.awaitState(t, receiveActive, 10*time.Second)
	before := rig.lease.Status()
	if code, body := get(); code != http.StatusOK || body["role"] != listenerwire.RoleActive {
		t.Fatalf("control: /healthz before the replacement = %d %v, want 200 active", code, body)
	}

	refusing := allowed
	refusing.Grant.Subscribe.Deny = []string{subject}
	server.Regrant(t, refusing)
	rig.client.ConnectedConn().Close()
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the refused resubscription to be named at ERROR", func() bool {
		return len(linesIn(rig.logs.String(), durableGrantRefusedLine, map[string]any{"level": "ERROR", "subject": subject})) > 0
	})
	var code int
	var body map[string]any
	if !testwait.Holds(10*time.Second, testwait.Poll, func() bool {
		code, body = get()
		return code == http.StatusServiceUnavailable && strings.Contains(fmt.Sprint(body["error"]), "subscri")
	}) {
		t.Fatalf("/healthz while the resubscription is refused = %d %v, want 503 for the subscription", code, body)
	}
	var status leaseStatus
	if testwait.Holds(leaseTiming.receiveLost+2*leaseTiming.renewEvery, testwait.Poll, func() bool {
		status = rig.lease.Status()
		return !status.Holding || status.Term != before.Term
	}) {
		t.Fatalf("the refused resubscription cost the pod its lease: %+v, want term %d held", status, before.Term)
	}

	server.Regrant(t, allowed)
	publishDurable(t, rig.client, "after the grant returned")
	if got := awaitReceived(t, received, listenerWaitBound(t), "the pod whose grant returned"); got.data != "after the grant returned" {
		t.Fatalf("the pod received %q, want the message published after the grant returned", got.data)
	}
	if status := rig.lease.Status(); !status.Holding || status.Term != before.Term {
		t.Fatalf("the lease after the grant returned = %+v, want term %d held", status, before.Term)
	}
}
