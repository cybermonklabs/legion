package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/config"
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
	rig := newReceiverRigVia(t, relay.relayed, uri, machineID, "pod-a", handle, testReceiveTiming(), productionLeaseConfig())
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
	if err := rig.receiver.begin(t.Context(), info.Name, subject, 0, term, nil); err != nil {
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
		name, machineID  string
		state            receiveState
		hooksSucceed     bool
		markerUnreadable bool
	}{
		{name: "during a term that receives", machineID: "box-replaced-receiving", state: receiveActive},
		{name: "with no term", machineID: "box-replaced-no-term", state: receiveStandby},
		{name: "during a term that waits out an old build's binding", machineID: "box-replaced-waiting", state: receiveAwaitingBinding},
		{name: "during a term, ahead of hooks that succeed", machineID: "box-replaced-ahead", state: receiveActive, hooksSucceed: true},
		{name: "during a term, over a marker that cannot be read at first", machineID: "box-replaced-unreadable", state: receiveActive, markerUnreadable: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			uri := testnats.URL(t)
			admin := testnats.Connect(t, uri)
			t.Cleanup(admin.Close)
			if _, err := consumernames.CreateSessionBucket(testwait.Context(t), admin, bus.ConnRequester{Conn: admin}, 1, consumernames.StoreState{Boundary: 1}); err != nil {
				t.Fatalf("create the selection bucket: %v", err)
			}
			handle, received := recordingHandler()
			leaseTiming := productionLeaseConfig()
			leaseTiming.renewEvery = 500 * time.Millisecond
			rig := newReceiverRig(t, uri, row.machineID, "pod-a", handle, testReceiveTiming(), leaseTiming)
			gated := []gatedConnection{{name: "durable", connection: rig.client}}
			if err := guardFixedNaming(testwait.Context(t), config.Service{}, gated, rig.receiver.logger, fixedNamingRetry, func(err error) {
				t.Errorf("the reconnect stopped the listener: %v", err)
			}); err != nil {
				t.Fatalf("gate the durable's connection on the marker, as the start does: %v", err)
			}
			if err := rig.client.MarkerUnread(); err != nil {
				t.Fatalf("the marker gate before the replacement = %v, want it open", err)
			}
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
			var markerReads *atomic.Int32
			restoreMarker := func() {}
			if row.markerUnreadable {
				markerReads, restoreMarker = makeMarkerUnreadable(t, admin)
			}

			errHook := errors.New("rewatch interest cache: nats: no responders available for request")
			closed := rig.client.ConnectedConn()
			var runs atomic.Int32
			held := make(chan struct{})
			releaseHooks := sync.OnceFunc(func() { close(held) })
			defer releaseHooks()
			rig.hookBeforeTheReceivers(func(conn *natsgo.Conn) error {
				if conn == closed {
					return errHook
				}
				runs.Add(1)
				if !row.hooksSucceed {
					return errHook
				}
				<-held
				return nil
			})
			resumeRepair := func() {}
			if row.state == receiveActive {
				rig.receiver.rebindMu.Lock()
				resumeRepair = sync.OnceFunc(rig.receiver.rebindMu.Unlock)
				defer resumeRepair()
			}
			closed.Close()
			waitFor(t, "the earlier hook to run on the replacement connection", func() bool { return runs.Load() > 0 })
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
				if row.markerUnreadable {
					waitFor(t, "the receive loop to go on reading a marker that it cannot use", func() bool { return markerReads.Load() >= 3 })
					if rig.receiver.report().SubscriptionValid {
						t.Fatal("the receive loop subscribed on the replacement connection over a marker that it could not read")
					}
					restoreMarker()
				}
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
			if row.hooksSucceed {
				releaseHooks()
				waitFor(t, "every reconnect hook to succeed after the delivery", func() bool {
					stall, err := rig.client.HookStall()
					return stall == 0 && err == nil
				})
			}
			if status := rig.lease.Status(); !status.Holding || before.Holding && status.Term != before.Term {
				t.Fatalf("the lease after the delivery = %+v, want it held, in the term from before the replacement if there was one (%+v)", status, before)
			}

			if row.hooksSucceed {
				return
			}
			failed := runs.Load()
			waitFor(t, "the earlier hook to fail again after the delivery", func() bool { return runs.Load() > failed })
			if _, err := rig.client.HookStall(); !errors.Is(err, errHook) {
				t.Fatalf("the client's last hook failure = %v, want the earlier hook's", err)
			}
		})
	}
}

func makeMarkerUnreadable(t *testing.T, conn *natsgo.Conn) (reads *atomic.Int32, restore func()) {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	kv, err := js.KeyValue(consumernames.SessionBucket)
	if err != nil {
		t.Fatalf("open the selection bucket: %v", err)
	}
	marker, err := kv.Get(consumernames.SentinelKey)
	if err != nil {
		t.Fatalf("read the marker before it becomes unreadable: %v", err)
	}
	storeStreamInfoOverTheSentinel(t, conn)
	reads = &atomic.Int32{}
	if _, err := conn.Subscribe("$JS.API.STREAM.MSG.GET.KV_"+consumernames.SessionBucket, func(*natsgo.Msg) { reads.Add(1) }); err != nil {
		t.Fatalf("observe the reads of the marker: %v", err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the observer of the marker's reads: %v", err)
	}
	return reads, func() {
		t.Helper()
		if _, err := kv.Put(consumernames.SentinelKey, marker.Value()); err != nil {
			t.Fatalf("make the marker readable again: %v", err)
		}
	}
}

// refusedReceiverLeaseTiming is the lease of a row that wants a refused receiver to keep its term.
// The validity is longer than the row, so one renewal the server leaves unanswered on a loaded
// runner does not end the term. receiveLost stays the production's, on a clock that runs: it is
// the bound past which a pod whose receive connection is down gives the lease up, and the rows
// want a refusal not to count as that.
func refusedReceiverLeaseTiming() leaseConfig {
	timing := productionLeaseConfig()
	timing.renewEvery = 500 * time.Millisecond
	timing.ttl = 10 * time.Minute
	return timing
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
	leaseTiming := refusedReceiverLeaseTiming()
	timing := testReceiveTiming()
	timing.alarmAfter = 300 * time.Millisecond
	rig := newReceiverRigAs(t, server.URL(), server.URL(), seed, "box-refused-rebind", "pod-a", handle, timing, leaseTiming)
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
	failing := func() float64 {
		ms, _ := body["receive_failing_ms"].(float64)
		return ms
	}
	refusalReported := func() bool {
		code, body = get()
		return code == http.StatusServiceUnavailable && body["status"] == listenerwire.HealthUnhealthy && body["role"] == listenerwire.RoleActive &&
			strings.Contains(fmt.Sprint(body["error"]), bus.ErrSubscriptionRefused.Error()) && failing() > 0
	}
	if !testwait.Holds(10*time.Second, testwait.Poll, refusalReported) {
		t.Fatalf("/healthz while the resubscription is refused = %d %v, want 503 unhealthy, role active, with the refusal and how long it has lasted", code, body)
	}
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the refused resubscription to reach the delivery alarm", func() bool { return durableAlarms(rig.logs) > 0 })
	alarm := durableAlarmRecords(rig.logs)[0]
	waited, _ := alarm["waited_ms"].(float64)
	if waited < float64(timing.alarmAfter.Milliseconds()) || alarm["consumer"] != rig.consumer || !strings.Contains(fmt.Sprint(alarm["reason"]), bus.ErrSubscriptionRefused.Error()) {
		t.Fatalf("the refused resubscription's alarm = %v, want the refusal of %s at or after %s", alarm, rig.consumer, timing.alarmAfter)
	}
	if !testwait.Holds(10*time.Second, testwait.Poll, func() bool { return refusalReported() && failing() >= waited }) {
		t.Fatalf("/healthz after the alarm = %d %v, want the refusal still reported, for at least the alarm's %v ms", code, body, waited)
	}
	var status leaseStatus
	if testwait.Holds(leaseTiming.receiveLost+2*leaseTiming.renewEvery, testwait.Poll, func() bool {
		status = rig.lease.Status()
		return !status.Holding || status.Term != before.Term
	}) {
		t.Fatalf("the refused resubscription cost the pod its lease: %+v, want term %d held", status, before.Term)
	}

	monitorClock := clocktest.New(time.Now())
	monitorStart := monitorClock.Now()
	monitorCtx, stopMonitor := context.WithCancel(context.Background())
	monitorDone := make(chan struct{})
	monitorResults := make(chan error, 1)
	terminated := make(chan struct{}, 1)
	go func() {
		defer close(monitorDone)
		runSelfHealthMonitor(monitorCtx, monitorClock, rig.receiver.logger,
			func() error {
				err := rig.receiver.probe(monitorCtx)
				monitorResults <- err
				return err
			},
			func(error) bool { return true },
			func() bool { return true },
			func() error { return rig.receiver.resubscribe(monitorCtx) },
			func() { terminated <- struct{}{} },
			30*time.Second, 3)
	}()
	defer func() {
		stopMonitor()
		testwait.Receive(t, "the refusal monitor to stop", monitorDone)
	}()
	for tick := 1; tick <= 4; tick++ {
		due := monitorStart.Add(time.Duration(tick) * 30 * time.Second)
		testwait.Until(t, "the refusal monitor to await its next check without restarting", func() (string, bool) {
			select {
			case <-terminated:
				t.Fatal("the self-health monitor restarted the pod while its subscription grant was refused")
			default:
			}
			return fmt.Sprint(monitorClock.Armed()), slices.Contains(monitorClock.Armed(), due)
		})
		monitorClock.Set(due)
		testwait.Receive(t, "the monitor to probe the refused subscription", monitorResults)
	}
	select {
	case <-terminated:
		t.Fatal("the self-health monitor restarted the pod after its refused-subscription checks")
	default:
	}
	stopMonitor()
	testwait.Receive(t, "the refusal monitor to return before the grant is restored", monitorDone)

	rig.receiver.mu.Lock()
	failingSince := rig.receiver.failingSince
	rig.receiver.mu.Unlock()
	readSubject := "$JS.API.CONSUMER.INFO." + bus.Stream + "." + rig.consumer
	different := allowed
	different.Grant.Publish.Deny = []string{readSubject}
	server.Regrant(t, different)
	testwait.WithinPolling(t, 15*time.Second, testwait.Poll, "the retry to report the denied durable read at ERROR", func() bool {
		return len(linesIn(rig.logs.String(), durableGrantRefusedLine,
			map[string]any{"level": "ERROR", "subject": readSubject})) > 0
	})
	rig.receiver.mu.Lock()
	since, reason, stillRefused := rig.receiver.failingSince, rig.receiver.failingReason, rig.receiver.failingRefused
	rig.receiver.mu.Unlock()
	if !since.Equal(failingSince) || !stillRefused || !strings.Contains(reason, "read the durable consumer") || !strings.Contains(reason, bus.ErrPublishDenied.Error()) {
		t.Fatalf("the denied read lost its timing or refusal classification: since=%s want=%s refused=%t reason=%q",
			since, failingSince, stillRefused, reason)
	}

	server.Regrant(t, allowed)
	publishDurable(t, rig.client, "after the grant returned")
	if got := awaitReceived(t, received, 15*time.Second, "the retry to deliver without a self-health monitor tick"); got.data != "after the grant returned" {
		t.Fatalf("the pod received %q, want the message published after the grant returned", got.data)
	}
	if status := rig.lease.Status(); !status.Holding || status.Term != before.Term {
		t.Fatalf("the lease after the grant returned = %+v, want term %d held", status, before.Term)
	}
	if !testwait.Holds(10*time.Second, testwait.Poll, func() bool {
		code, body = get()
		return code == http.StatusOK && body["status"] == listenerwire.HealthHealthy && body["role"] == listenerwire.RoleActive &&
			body["error"] == nil && body["receive_failing_ms"] == nil
	}) {
		t.Fatalf("/healthz after the grant returned = %d %v, want 200 healthy, role active and no refusal", code, body)
	}
}

func TestARefusedDurableReadAfterReplacementKeepsTheLeaseUntilTheGrantReturns(t *testing.T) {
	t.Parallel()
	const subject = "refused.read.delivery"
	seed, public := testnats.User(t)
	allowed := testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: []string{">"}},
		Subscribe: testnats.GrantRules{Allow: []string{">"}},
	}}
	server := testnats.StartGranted(t, allowed)
	handle, received := recordingHandler()
	leaseTiming := refusedReceiverLeaseTiming()
	timing := testReceiveTiming()
	timing.alarmAfter = 300 * time.Millisecond
	rig := newReceiverRigAs(t, server.URL(), server.URL(), seed, "box-refused-read", "pod-a", handle, timing, leaseTiming)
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

	readSubject := "$JS.API.CONSUMER.INFO." + bus.Stream + "." + rig.consumer
	refusing := allowed
	refusing.Grant.Publish.Deny = []string{readSubject}
	server.Regrant(t, refusing)
	rig.client.ConnectedConn().Close()
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the refused durable read to be named at ERROR", func() bool {
		return len(linesIn(rig.logs.String(), durableGrantRefusedLine, map[string]any{"level": "ERROR", "subject": readSubject})) > 0
	})
	var code int
	var body map[string]any
	refusalReported := func() bool {
		code, body = get()
		ms, _ := body["receive_failing_ms"].(float64)
		return code == http.StatusServiceUnavailable && body["status"] == listenerwire.HealthUnhealthy && body["role"] == listenerwire.RoleActive &&
			strings.Contains(fmt.Sprint(body["error"]), bus.ErrPublishDenied.Error()) && ms > 0
	}
	if !testwait.Holds(10*time.Second, testwait.Poll, refusalReported) {
		t.Fatalf("/healthz while the durable read is refused = %d %v, want 503 unhealthy, role active, with the refusal and how long it has lasted", code, body)
	}
	var status leaseStatus
	if testwait.Holds(leaseTiming.receiveLost+2*leaseTiming.renewEvery, testwait.Poll, func() bool {
		status = rig.lease.Status()
		return !status.Holding || status.Term != before.Term
	}) {
		t.Fatalf("the refused durable read cost the pod its lease: %+v, want term %d held; logs:\n%s", status, before.Term, rig.logs.String())
	}
	if !refusalReported() {
		t.Fatalf("/healthz past receiveLost = %d %v, want 503 unhealthy, role active with the refusal", code, body)
	}

	server.Regrant(t, allowed)
	publishDurable(t, rig.client, "after the read grant returned")
	if got := awaitReceived(t, received, 15*time.Second, "the retry to deliver once the read grant returns"); got.data != "after the read grant returned" {
		t.Fatalf("the pod received %q, want the message published after the grant returned", got.data)
	}
	if status = rig.lease.Status(); !status.Holding || status.Term != before.Term {
		t.Fatalf("the lease after the read grant returned = %+v, want term %d held", status, before.Term)
	}
	if !testwait.Holds(10*time.Second, testwait.Poll, func() bool {
		code, body = get()
		return code == http.StatusOK && body["status"] == listenerwire.HealthHealthy && body["role"] == listenerwire.RoleActive &&
			body["error"] == nil && body["receive_failing_ms"] == nil
	}) {
		t.Fatalf("/healthz after the read grant returned = %d %v, want 200 healthy, role active and no refusal", code, body)
	}
}

func TestARefusedInPlaceResubscriptionKeepsTheLeaseAcrossMonitorRounds(t *testing.T) {
	t.Parallel()
	const machineID, instance = "refused-monitor", "pod-refused-monitor"
	seed, public := testnats.User(t)
	allowed := testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: []string{">"}},
		Subscribe: testnats.GrantRules{Allow: []string{">"}},
	}}
	server := testnats.StartGranted(t, allowed)
	listener := startListenerProcess(t, fastHealthHeldWindowsListenerBinary(t), server.URL(), machineID,
		bus.NkeySeedEnvVar+"="+seed, "ENVOY_INSTANCE_ID="+instance)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("listener output:\n%s", listener.Output.String())
		}
	})
	listener.waitHealthy(t)
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	consumer := bus.ListenerDurable(machineID)
	info, err := js.ConsumerInfo(bus.Stream, consumer)
	if err != nil {
		t.Fatalf("read the active durable: %v", err)
	}
	kv, err := js.KeyValue(bus.ListenerStateBucket)
	if err != nil {
		t.Fatalf("open the active lease: %v", err)
	}
	record := func() leaseRecord {
		t.Helper()
		entry, err := kv.Get(bus.ListenerLeaseKey(machineID))
		if err != nil {
			t.Fatalf("read the active lease: %v", err)
		}
		record, err := decodeLeaseRecord(entry.Value())
		if err != nil {
			t.Fatalf("decode the active lease: %v", err)
		}
		return record
	}
	before := record()
	var rounds atomic.Int32
	if _, err := admin.Subscribe("$JS.API.STREAM.INFO.KV_"+bus.SessionBucket, func(*natsgo.Msg) { rounds.Add(1) }); err != nil {
		t.Fatalf("observe the monitor's bucket reads: %v", err)
	}
	if err := admin.Flush(); err != nil {
		t.Fatalf("flush the monitor observer: %v", err)
	}
	refusing := allowed
	refusing.Grant.Subscribe.Deny = []string{info.Config.DeliverSubject}
	server.Regrant(t, refusing)
	listener.WaitForOutput(t, "self-health rebuild failed")
	testwait.WithinPolling(t, 10*time.Second, 20*time.Millisecond, "the receiver to report the monitor's refused subscription", func() bool {
		select {
		case <-listener.Exited:
			t.Fatal("the listener exited while the subscription grant was refused")
		default:
		}
		return len(linesIn(listener.Output.String(), durableGrantRefusedLine,
			map[string]any{"level": "ERROR", "subject": info.Config.DeliverSubject})) > 0
	})
	afterRefusal := rounds.Load()
	testwait.WithinPolling(t, 10*time.Second, 20*time.Millisecond, "more than three real monitor rounds after the refusal", func() bool {
		select {
		case <-listener.Exited:
			t.Fatal("the listener exited during the refused-subscription monitor rounds")
		default:
		}
		return rounds.Load() >= afterRefusal+5
	})
	code, raw := callListener(t, listener.port, http.MethodGet, "/healthz", "")
	var body map[string]any
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatalf("decode /healthz: %v: %s", err, raw)
	}
	duration, _ := body["receive_failing_ms"].(float64)
	if code != http.StatusServiceUnavailable || body["role"] != listenerwire.RoleActive ||
		!strings.Contains(fmt.Sprint(body["error"]), bus.ErrSubscriptionRefused.Error()) || duration <= 0 {
		t.Fatalf("/healthz during the refusal = %d %s, want 503 active naming the refusal and its duration", code, raw)
	}
	after := record()
	if after.AcquisitionID != before.AcquisitionID || after.Released {
		t.Fatalf("the refusal changed the lease: before %+v, after %+v", before.leaseFields, after.leaseFields)
	}
	if line := disconnectLine(listener.Output.String(), "envoy-listener "+instance+bus.PrivacyRequiredSuffix); line != "" {
		t.Fatalf("the receive connection changed during the in-place refusal: %s", line)
	}
	if code, raw := callListener(t, listener.port, http.MethodGet, "/livez", ""); code != http.StatusNoContent {
		t.Fatalf("/livez during the refusal = %d %s, want 204", code, raw)
	}
	server.Regrant(t, allowed)
	testwait.WithinPolling(t, 15*time.Second, 50*time.Millisecond, "the same process to recover after the subscription grant returns", func() bool {
		code, raw = callListener(t, listener.port, http.MethodGet, "/healthz", "")
		return code == http.StatusOK && strings.Contains(raw, `"status":"healthy"`)
	})
}
