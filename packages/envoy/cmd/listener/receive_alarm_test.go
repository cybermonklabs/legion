package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func durableAlarms(logs *cmdtest.LockedBuffer) int {
	return len(durableAlarmRecords(logs))
}

func durableAlarmRecords(logs *cmdtest.LockedBuffer) []map[string]any {
	var records []map[string]any
	for line := range strings.SplitSeq(logs.String(), "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) == nil && record["msg"] == "lease holder cannot deliver from the durable" && record["level"] == "ERROR" {
			records = append(records, record)
		}
	}
	return records
}

// During the first roll onto the lease, the durable is push-bound by a build from before it
// (nats.Bind). The pod that takes the lease from an absent record waits that binding out, renewing
// its lease, alarms at ERROR once it has waited past the alarm threshold and again at each repeat,
// neither deletes the durable to take it nor rewrites its policy under the old build (whose
// nats.Bind refuses a durable whose filter is not its own), receives nothing while the old build
// holds the durable (a message published then goes to the old build alone), and receives as soon
// as the old build lets go, correcting the policy then.
func TestAPreLeaseBindingIsWaitedOutAndAlarmedOn(t *testing.T) {
	uri := testnats.URL(t)
	const machineID = "box-pre-lease"
	consumer := bus.ListenerDurable(machineID)
	old, binding := durableHeldElsewhere(t, uri, consumer)
	before, err := old.JS().ConsumerInfo(bus.Stream, consumer)
	if err != nil {
		t.Fatalf("consumer info: %v", err)
	}

	timing := testReceiveTiming()
	timing.alarmAfter, timing.alarmEvery = 300*time.Millisecond, 200*time.Millisecond
	handle, received := recordingHandler()
	leaseTiming := productionLeaseConfig()
	rig := newReceiverRig(t, uri, machineID, "pod-new", handle, timing, leaseTiming)
	leaseClock := clocktest.New(time.Now())
	rig.lease.now = leaseClock.Now
	rig.lease.Start(context.Background(), nil)
	rig.receiver.Start(nil)
	rig.awaitState(t, receiveAwaitingBinding, 10*time.Second)
	waitFor(t, "the alarm and its repeat", func() bool { return durableAlarms(rig.logs) >= 2 })
	validity := leaseTiming.ttl - leaseTiming.margin
	for range validity / leaseTiming.renewEvery {
		leaseClock.Advance(leaseTiming.renewEvery)
		rig.lease.wake()
		waitFor(t, "the waiting pod to renew its lease", func() bool {
			return rig.lease.Status().ValidUntil.Equal(leaseClock.Now().Add(validity))
		})
	}
	if !rig.lease.Holding() {
		t.Fatal("the waiting pod let its lease lapse")
	}
	if state := rig.receiver.report().State; state != receiveAwaitingBinding {
		t.Fatalf("the receive loop is %s while the old build holds the durable, want it waiting", state)
	}
	if !binding.IsValid() {
		t.Fatal("the old build's binding is gone")
	}
	info, err := old.JS().ConsumerInfo(bus.Stream, consumer)
	if err != nil || !info.Created.Equal(before.Created) || !info.PushBound || !reflect.DeepEqual(info.Config, before.Config) {
		t.Fatalf("the durable while the new pod waits: %+v %v, want the old build's as it made it, still push-bound", info, err)
	}
	publishDurable(t, rig.client, "while the old build holds it")
	noneReceived(t, received, time.Second, "the pod waiting out the old build's binding")
	waitFor(t, "the old build to ack the message published while it held the durable", func() bool {
		info, err := old.JS().ConsumerInfo(bus.Stream, consumer)
		return err == nil && info.Delivered.Consumer >= 1 && info.NumAckPending == 0
	})

	old.Close()
	rig.awaitState(t, receiveActive, 5*time.Second)
	publishDurable(t, rig.client, "after the old build")
	if message := awaitReceived(t, received, 5*time.Second, "the new pod"); message.data != "after the old build" {
		t.Fatalf("the new pod received %q", message.data)
	}
	info, err = rig.client.JS().ConsumerInfo(bus.Stream, consumer)
	if err != nil || !info.Created.Equal(before.Created) || info.Config.FilterSubject != consumerFilterAll || info.Config.AckWait != consumerAckWait {
		t.Fatalf("the durable once the new pod receives: %+v %v, want the same durable under the consumer policy", info, err)
	}
}

func durableReads(t *testing.T, uri, consumer string) *atomic.Int64 {
	t.Helper()
	var reads atomic.Int64
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	if _, err := conn.Subscribe("$JS.API.CONSUMER.INFO."+bus.Stream+"."+consumer, func(*natsgo.Msg) { reads.Add(1) }); err != nil {
		t.Fatalf("subscribe to the reads of %s: %v", consumer, err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the subscription to the reads of %s: %v", consumer, err)
	}
	return &reads
}

// A pod waiting out a pre-lease build's binding reads the durable every durablePoll, so it
// receives within one poll of that build's exit rather than at the end of a backoff that grows
// with each read. At a 50 ms poll six of the pod's reads find the binding, counted as the server
// takes them (durableReads); then the old build exits, and the pod receives within 2 s of that.
// A receive.go whose wait between reads doubles from durablePoll fails the row: its seventh read
// comes 3.2 s after its sixth.
func TestAHeldDurableIsTakenWithinOnePollOfItsRelease(t *testing.T) {
	// Not parallel: the pod must receive within 2 s of the old build's exit.
	uri := testnats.URL(t)
	const machineID = "box-poll-release"
	consumer := bus.ListenerDurable(machineID)
	old, _ := durableHeldElsewhere(t, uri, consumer)
	reads := durableReads(t, uri, consumer)

	rig := startReceiverRigOnHeldLeaseClock(t, uri, machineID, "pod-new", func(_ context.Context, msg *natsgo.Msg) { _ = msg.Ack() }, testReceiveTiming(), testLeaseTiming())
	rig.awaitState(t, receiveAwaitingBinding, 10*time.Second)
	waiting := reads.Load()
	waitFor(t, "six reads of the held durable by the waiting pod", func() bool { return reads.Load() >= waiting+6 })
	if state := rig.receiver.report().State; state != receiveAwaitingBinding {
		t.Fatalf("the receive loop is %s after %d reads of the durable the old build holds, want it waiting", state, reads.Load()-waiting)
	}
	refused := reads.Load() - waiting

	released := time.Now()
	old.Close()
	var after time.Duration
	if !testwait.Holds(5*time.Second, time.Millisecond, func() bool {
		if rig.receiver.report().State != receiveActive {
			return false
		}
		after = time.Since(released)
		return true
	}) {
		t.Fatalf("the pod never received the durable within 5s of the old build's exit, after %d of its reads found the binding", refused)
	}
	if after > 2*time.Second {
		t.Fatalf("the pod received %s after the old build's exit, after %d of its reads found the binding, want within 2s at a 50ms poll",
			after.Round(time.Millisecond), refused)
	}
}

// A stop ends a pod's wait for a pre-lease build's binding at once, not at the wait's next read of
// the durable, so the listener's ordered shutdown goes on inside its budget, and the old build
// keeps its binding. At a 10 s poll Stop returns within 2 s of its call. A receive.go whose wait
// between reads is a plain time.Sleep(durablePoll), deaf to the stop, fails the row: Stop returns
// only once that wait is out.
func TestAStopEndsTheWaitForAHeldDurableAtOnce(t *testing.T) {
	// Not parallel: Stop must return within 2 s of its call.
	uri := testnats.URL(t)
	const machineID = "box-stop-waiting"
	consumer := bus.ListenerDurable(machineID)
	old, binding := durableHeldElsewhere(t, uri, consumer)

	timing := testReceiveTiming()
	timing.durablePoll = 10 * time.Second
	rig := startReceiverRigOnHeldLeaseClock(t, uri, machineID, "pod-new", func(_ context.Context, msg *natsgo.Msg) { _ = msg.Ack() }, timing, testLeaseTiming())
	rig.awaitState(t, receiveAwaitingBinding, 10*time.Second)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	stopping := time.Now()
	rig.receiver.Stop(ctx)
	if took := time.Since(stopping); took > 2*time.Second {
		t.Fatalf("Stop returned %s after its call, want at once rather than at the wait's next read, 10s apart", took.Round(time.Millisecond))
	}
	if !binding.IsValid() {
		t.Fatal("the old build's binding is gone after the waiting pod stopped")
	}
	info, err := old.JS().ConsumerInfo(bus.Stream, consumer)
	if err != nil || !info.PushBound {
		t.Fatalf("the durable after the waiting pod stopped: %+v %v, want the old build's binding still push-bound", info, err)
	}
}

func consumerInfoUnansweredNATS(t *testing.T, machineID string) (granted, unanswered string) {
	t.Helper()
	_, uri := testnats.Start(t)
	relay := testnats.StartUnansweredRelayOn(t, uri, "$JS.API.CONSUMER.INFO."+bus.Stream+"."+bus.ListenerDurable(machineID))
	relay.Arm(1 << 30)
	return uri, relay.URL()
}

func refusedDurableHolder(t *testing.T, machineID, step string, deny ...string) {
	t.Helper()
	seed, public := testnats.User(t)
	uri := testnats.StartNkeyDenied(t, public, deny...)
	rig := newReceiverRigAs(t, uri, uri, seed, machineID, "pod-a", func(_ context.Context, msg *natsgo.Msg) { _ = msg.Ack() }, testReceiveTiming(), testLeaseTiming())
	rig.lease.now = clocktest.New(time.Now()).Now
	rig.lease.Start(context.Background(), nil)
	waitFor(t, "pod-a to take the lease", rig.lease.Holding)
	started := time.Now()
	rig.receiver.Start(nil)
	refusals := func() []map[string]any {
		return linesIn(rig.logs.String(), durableGrantRefusedLine, map[string]any{"level": "ERROR"})
	}
	waitFor(t, "pod-a to name the grant's refusal at ERROR", func() bool { return len(refusals()) > 0 })
	if took := time.Since(started); took > 3*time.Second {
		t.Fatalf("pod-a named the refusal %s after its receive loop started, want within 3s, as the server's refusal arrives", took.Round(time.Millisecond))
	}
	first := refusals()[0]
	subject, text := fmt.Sprint(first["subject"]), fmt.Sprint(first["error"])
	if !slices.Contains(deny, subject) || !strings.Contains(text, step) || !strings.Contains(text, `Permissions Violation for Publish to "`+subject+`"`) {
		t.Fatalf("pod-a's refusal line = %v, want one of %q as its subject and an error naming %q and the server's violation of it", first, deny, step)
	}
	waitFor(t, "pod-a to try again and name the refusal again", func() bool { return len(refusals()) >= 2 })
	if report := rig.receiver.report(); report.State != receivePreparing || !report.Refused || !rig.lease.Holding() {
		t.Fatalf("pod-a after a second refused try: %+v, holding %v; want it preparing the durable, the refusal reported and the lease kept", report, rig.lease.Holding())
	}
}

// A lease holder whose create of its durable the NATS grant refuses stays up and tries again,
// naming the refusal at ERROR at each try as the server's answer arrives. It catches a holder that
// stops trying at this refusal, and one that reads the refusal only after the create's own 10 s
// wait.
func TestAHolderWhoseDurableCreateTheGrantRefusesNamesItAtOnceAndTriesAgain(t *testing.T) {
	const machineID = "box-create-refused"
	consumer := bus.ListenerDurable(machineID)
	create := "$JS.API.CONSUMER.CREATE." + bus.Stream + "." + consumer
	refusedDurableHolder(t, machineID, "create the durable consumer", create, create+".>", "$JS.API.CONSUMER.DURABLE.CREATE."+bus.Stream+"."+consumer)
}

// A lease holder whose read of its durable the NATS grant refuses stays up and tries again,
// naming the refusal at ERROR at each try as the server's answer arrives. It catches a holder that
// stops trying at this refusal, and one whose read waits out its own 10 s before it names it.
func TestAHolderWhoseDurableReadTheGrantRefusesNamesItAtOnceAndTriesAgain(t *testing.T) {
	const machineID = "box-read-refused"
	refusedDurableHolder(t, machineID, "read the durable consumer", "$JS.API.CONSUMER.INFO."+bus.Stream+"."+bus.ListenerDurable(machineID))
}

// A lease holder that cannot prepare its durable (here its reads of it go unanswered) says so in
// /healthz, 200 degraded with the reason, and once its failures have lasted the alarm bound, timed
// from the start of the first, logs the alarm line at ERROR with that reason and gives the lease
// up: the other pod takes it at its next poll and delivers from the machine's deployed durable
// what was published meanwhile, and the stuck pod, a standby again, does not take it back from a
// pod that receives. It catches a holder that retries forever and renews its lease, so that no
// standby ever tries, /healthz answers 200 healthy and no alarm fires.
func TestAHolderThatCannotPrepareItsDurableAlarmsAndGivesTheLeaseUp(t *testing.T) {
	t.Parallel()
	const machineID = "box-stuck"
	granted, denied := consumerInfoUnansweredNATS(t, machineID)
	handle, received := recordingHandler()
	standby := newReceiverRig(t, granted, machineID, "pod-b", handle, testReceiveTiming(), patientLeaseTiming())
	if _, _, err := attemptListenerDurable(context.Background(), standby.client, standby.consumer, durableReceivable, nil, ""); err != nil {
		t.Fatalf("create the durable: %v", err)
	}
	timing := testReceiveTiming()
	timing.alarmAfter = 15 * time.Second
	stuckHandle, stuckReceived := recordingHandler()
	stuck := newReceiverRigVia(t, denied, granted, machineID, "pod-stuck", stuckHandle, timing, patientLeaseTiming())
	stuck.lease.now = clocktest.New(time.Now()).Now
	stuck.lease.Start(context.Background(), nil)
	stuck.receiver.Start(nil)
	stuck.awaitState(t, receivePreparing, 10*time.Second)
	standby.lease.now = clocktest.New(time.Now()).Now
	standby.lease.Start(context.Background(), nil)
	standby.receiver.Start(nil)
	waitFor(t, "pod-b to read pod-stuck's lease", func() bool {
		return standby.lease.Status().ActiveInstance == "pod-stuck"
	})
	publishDurable(t, standby.client, "while the holder is stuck")

	get := healthzFor(t, stuck.client, stuck.receiver)
	var code int
	var body map[string]any
	testwait.WithinPolling(t, 15*time.Second, 50*time.Millisecond, "pod-stuck's /healthz to report its failing durable", func() bool {
		code, body = get()
		return body["receive_failing_ms"] != nil
	})
	if code != http.StatusOK || body["status"] != "degraded" || body["role"] != "standby" || body["receive"] != receivePreparing.String() ||
		!strings.Contains(fmt.Sprint(body["error"]), "read the durable consumer") {
		t.Fatalf("pod-stuck's /healthz while its durable read fails = %d %v, want 200 degraded, role standby, receive %q and an error naming the failed read",
			code, body, receivePreparing.String())
	}
	if durableAlarms(stuck.logs) != 0 {
		t.Fatal("pod-stuck alarmed before its failures lasted the alarm bound")
	}

	message := awaitReceived(t, received, 30*time.Second, "pod-b once pod-stuck gave the lease up")
	if message.data != "while the holder is stuck" {
		t.Fatalf("pod-b received %q", message.data)
	}
	alarms := durableAlarmRecords(stuck.logs)
	if len(alarms) != 1 || !strings.Contains(fmt.Sprint(alarms[0]["reason"]), "read the durable consumer") {
		t.Fatalf("pod-stuck's alarms: %v, want one at ERROR whose reason names the failed read", alarms)
	}
	if waited, _ := alarms[0]["waited_ms"].(float64); time.Duration(waited)*time.Millisecond < timing.alarmAfter {
		t.Fatalf("pod-stuck alarmed after %v ms of failures, want the %s bound", alarms[0]["waited_ms"], timing.alarmAfter)
	}
	var stuckHolding, standbyHolding bool
	if testwait.Holds(time.Second, testwait.Poll, func() bool {
		stuckHolding, standbyHolding = stuck.lease.Holding(), standby.lease.Holding()
		return stuckHolding || !standbyHolding
	}) {
		t.Fatalf("after the give-up: pod-stuck holding %v, pod-b holding %v; want pod-b alone", stuckHolding, standbyHolding)
	}
	if code, body := get(); code != http.StatusOK || body["status"] != "healthy" || body["role"] != "standby" || body["active_instance"] != "pod-b" {
		t.Fatalf("pod-stuck's /healthz after the give-up = %d %v, want 200 healthy, a standby naming pod-b", code, body)
	}
	noneReceived(t, stuckReceived, time.Millisecond, "pod-stuck")
}

// Two pods of one machine, each connected as the machine's nkey user holding exactly the grant
// envoy-infra renders for a listener (testnats.ListenerGrant), bus and lease connection alike.
// pod-x takes the lease while a pre-lease build binds the durable, waits that binding out, and
// then cannot read its durable for the alarm bound, so it gives the lease up. pod-y takes it,
// waits the binding out in its turn, receives once the old build exits, and dies hard (its
// connections cut, no release) with a message in hand. pod-x takes the expired record: that term
// is over a dead holder's record, not pod-x's own resumed after a lapse, so it settles, holding
// what it receives until the dead pod's message is back at its ack wait, and delivers that
// message before the newer one. A give-up that left pod-x counting the binding it had waited out
// as its own would keep the term from settling, and pod-x would deliver the newer message first,
// the dead pod's one ack wait later.
func TestAPodThatGaveTheLeaseUpWhileWaitingOutABindingSettlesAHardTakeoverAfterIt(t *testing.T) {
	// Not parallel. Each pod's lease reads a clock held still, so no late renewal on a loaded
	// runner lapses a term: a lapse of pod-x's term while it waits the binding out resumes it as
	// a term that must settle, and pod-y then takes a record that tells it to receive beside the
	// binding. pod-x's clock moves only by the TTL, where the row needs pod-x to find pod-y's
	// record expired.
	const machineID = "box-gave-up"
	seed, public := testnats.User(t)
	granted := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.ListenerGrant(t, machineID)})
	consumer := bus.ListenerDurable(machineID)
	old, _ := durableHeldElsewhere(t, granted.AdminURL, consumer)
	admin, err := bus.ConnectOwningStream([]string{granted.AdminURL}, bus.WithReplicas(1), bus.WithName("receive-test admin"))
	if err != nil {
		t.Fatalf("connect the admin: %v", err)
	}
	t.Cleanup(admin.Close)

	xLink := startListenerRelay(t, granted.URL())
	timing := testReceiveTiming()
	timing.alarmAfter = 2 * time.Second
	handle, received := recordingHandler()
	x := newReceiverRigAs(t, xLink.relayed, granted.URL(), seed, machineID, "pod-x", handle, timing, testLeaseTiming())
	xLeaseClock := clocktest.New(time.Now())
	x.lease.now = xLeaseClock.Now
	x.lease.Start(context.Background(), nil)
	x.receiver.Start(nil)
	x.awaitState(t, receiveAwaitingBinding, 10*time.Second)

	yLink, yLeaseLink := startListenerRelay(t, granted.URL()), startListenerRelay(t, granted.URL())
	inHand, release := make(chan struct{}, 1), make(chan struct{})
	y := newReceiverRigAs(t, yLink.relayed, yLeaseLink.relayed, seed, machineID, "pod-y", func(context.Context, *natsgo.Msg) {
		select {
		case inHand <- struct{}{}:
		default:
		}
		<-release
	}, testReceiveTiming(), testLeaseTiming())
	t.Cleanup(func() { close(release) })
	y.lease.now = clocktest.New(time.Now()).Now
	y.lease.Start(context.Background(), nil)
	y.receiver.Start(nil)
	waitFor(t, "pod-y to read pod-x's lease", func() bool { return y.lease.Status().ActiveInstance == "pod-x" })

	thaw := xLink.freeze()
	t.Cleanup(thaw)
	waitFor(t, "pod-x to give the lease up and pod-y to take it", y.lease.Holding)
	if !strings.Contains(x.logs.String(), "giving the listener lease up") {
		t.Fatalf("pod-y holds the lease but pod-x never gave it up:\n%s", x.logs.String())
	}
	y.awaitState(t, receiveAwaitingBinding, 5*time.Second)
	old.Close()
	y.awaitState(t, receiveActive, 10*time.Second)
	thaw()
	waitFor(t, "pod-x's bus connection to answer again", func() bool {
		_, err := x.client.JS().ConsumerInfo(bus.Stream, consumer)
		return err == nil
	})
	if x.lease.Holding() {
		t.Fatal("pod-x took the lease back from pod-y")
	}

	publishDurable(t, admin, "older")
	select {
	case <-inHand:
	case <-time.After(5 * time.Second):
		t.Fatal("pod-y never took the older message")
	}
	yLink.sever()
	yLeaseLink.sever()
	waitFor(t, "the server to drop pod-y's binding, the older message still outstanding with it", func() bool {
		info, err := admin.JS().ConsumerInfo(bus.Stream, consumer)
		return err == nil && !info.PushBound && info.NumAckPending == 1
	})
	publishDurable(t, admin, "newer")

	x.takeExpiredRecord(t, xLeaseClock, "pod-x to take pod-y's expired lease")
	if status := x.lease.Status(); status.How != leaseTakenExpired || !status.Settle {
		t.Fatalf("pod-x's lease = %+v, want taken over pod-y's expired record, settling", status)
	}
	first := awaitReceived(t, received, consumerAckWait+5*time.Second, "pod-x's first message")
	second := awaitReceived(t, received, consumerAckWait+5*time.Second, "pod-x's second message")
	if first.data != "older" || second.data != "newer" {
		t.Fatalf("pod-x delivered %q then %q, want the older message pod-y died holding first", first.data, second.data)
	}
	if end := x.settleHoldEnd(t, time.Second); end["outcome"] != "settled" || end["messages"] != float64(2) {
		t.Fatalf("pod-x's settle hold ended %v, want settled holding both messages", end)
	}
}

// Two pods of one machine, each connected as the machine's nkey user holding exactly the grant
// envoy-infra renders for a listener. pod-x takes the lease while a pre-lease build binds the
// durable and waits that binding out; then its lease connection stalls past the lease's validity,
// so its term ends with the lease lost rather than given up. pod-x never subscribed, so its record
// says so, and pod-y, which takes that record as an expired one, waits the old build's binding out
// in its turn. The old build exits, pod-y receives, and dies hard (its connections cut, no release)
// with a message in hand. pod-x takes pod-y's expired record: the binding pod-x once waited out
// counts for nothing and the term settles, holding what it receives until the dead pod's message is
// back at its ack wait and delivering that before the newer one. A term that did not settle would
// deliver the newer message first, the dead pod's one ack wait later.
func TestAPodThatLostTheLeaseWhileWaitingOutABindingSettlesAHardTakeoverAfterIt(t *testing.T) {
	const machineID = "box-lost-lease"
	seed, public := testnats.User(t)
	granted := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.ListenerGrant(t, machineID)})
	consumer := bus.ListenerDurable(machineID)
	old, _ := durableHeldElsewhere(t, granted.AdminURL, consumer)
	admin, err := bus.ConnectOwningStream([]string{granted.AdminURL}, bus.WithReplicas(1), bus.WithName("receive-test admin"))
	if err != nil {
		t.Fatalf("connect the admin: %v", err)
	}
	t.Cleanup(admin.Close)

	xLeaseLink := startListenerRelay(t, granted.URL())
	handle, received := recordingHandler()
	leaseTiming := testLeaseTiming()
	x := newReceiverRigAs(t, granted.URL(), xLeaseLink.relayed, seed, machineID, "pod-x", handle, testReceiveTiming(), leaseTiming)
	xLeaseClock := clocktest.New(time.Now())
	x.lease.now = xLeaseClock.Now
	x.lease.Start(context.Background(), nil)
	x.receiver.Start(nil)
	x.awaitState(t, receiveAwaitingBinding, 10*time.Second)

	yLink, yLeaseLink := startListenerRelay(t, granted.URL()), startListenerRelay(t, granted.URL())
	inHand, release := make(chan struct{}, 1), make(chan struct{})
	y := newReceiverRigAs(t, yLink.relayed, yLeaseLink.relayed, seed, machineID, "pod-y", func(context.Context, *natsgo.Msg) {
		select {
		case inHand <- struct{}{}:
		default:
		}
		<-release
	}, testReceiveTiming(), leaseTiming)
	t.Cleanup(func() { close(release) })
	yLeaseClock := clocktest.New(time.Now())
	y.lease.now = yLeaseClock.Now
	y.lease.Start(context.Background(), nil)
	y.receiver.Start(nil)
	waitFor(t, "pod-y to read pod-x's lease", func() bool { return y.lease.Status().ActiveInstance == "pod-x" })

	thaw := xLeaseLink.freeze()
	t.Cleanup(thaw)
	xLeaseClock.Advance(leaseTiming.ttl - leaseTiming.margin)
	y.takeExpiredRecord(t, yLeaseClock, "pod-y to take pod-x's expired record")
	testwait.WithinPolling(t, 30*time.Second, 50*time.Millisecond, "pod-x's lease to lapse, ending its term", func() bool {
		return strings.Contains(x.logs.String(), "listener lease lapsed")
	})
	if strings.Contains(x.logs.String(), "giving the listener lease up") {
		t.Fatalf("pod-x gave the lease up; this row ends its term by losing the lease:\n%s", x.logs.String())
	}
	y.awaitState(t, receiveAwaitingBinding, 10*time.Second)
	old.Close()
	y.awaitState(t, receiveActive, 10*time.Second)
	thaw()
	waitFor(t, "pod-x to step down to a standby", func() bool {
		return !x.lease.Holding() && x.lease.Status().ActiveInstance == "pod-y"
	})

	publishDurable(t, admin, "older")
	select {
	case <-inHand:
	case <-time.After(5 * time.Second):
		t.Fatal("pod-y never took the older message")
	}
	yLink.sever()
	yLeaseLink.sever()
	waitFor(t, "the server to drop pod-y's binding, the older message still outstanding with it", func() bool {
		info, err := admin.JS().ConsumerInfo(bus.Stream, consumer)
		return err == nil && !info.PushBound && info.NumAckPending == 1
	})
	publishDurable(t, admin, "newer")

	x.takeExpiredRecord(t, xLeaseClock, "pod-x to take pod-y's expired lease")
	if status := x.lease.Status(); status.How != leaseTakenExpired || !status.Settle {
		t.Fatalf("pod-x's lease = %+v, want taken over pod-y's expired record, settling", status)
	}
	first := awaitReceived(t, received, consumerAckWait+5*time.Second, "pod-x's first message")
	second := awaitReceived(t, received, consumerAckWait+5*time.Second, "pod-x's second message")
	if first.data != "older" || second.data != "newer" {
		t.Fatalf("pod-x delivered %q then %q, want the older message pod-y died holding first", first.data, second.data)
	}
	if end := x.settleHoldEnd(t, time.Second); end["outcome"] != "settled" || end["messages"] != float64(2) {
		t.Fatalf("pod-x's settle hold ended %v, want settled holding both messages", end)
	}
}

// A term taken from a hand-back candidate that ends before it ever subscribed - a holder stuck on
// its durable that gives the lease up, or a stop while it prepares - releases the record owing an
// ack wait, with unsettled and stale_binding still set. The record it took said its holder was
// subscribed, and no stopping pod ever saw this term receiving; a lost node's binding had the
// deliver subject to itself meanwhile, so what the durable pushed comes back only at its ack
// wait: the next holder's record carries the debt, which makes its term no candidate at all, it
// settles beside that binding for the 7 s cap, and the message the lost binding was pushed
// reaches its session before a newer one. A release that cleared stale_binding would have the
// next holder wait the binding out as a pre-lease build's, delivering nothing while it stands,
// and a term that stopped mid-hold may owe what it held, which only the debt says.
func TestATermThatNeverSubscribedOwesTheNextHolderAnAckWait(t *testing.T) {
	// Not parallel. pod-a's and pod-b's leases read held clocks. On a loaded runner pod-a's 400 ms
	// test lease lapsed every second or two, each renewal after a lapse resumed it as a new term,
	// and pod-a never gave the lease up within the test's wait. pod-b waits under its term for the
	// older message's ack wait, and a lapse would restart its hold.
	for _, row := range []struct {
		name, machineID string
		giveUp          bool
	}{
		{"gives the lease up", "box-handback-giveup", true},
		{"stops before it subscribed", "box-handback-stop", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			granted, denied := consumerInfoUnansweredNATS(t, row.machineID)
			client := bindAsADeadHolder(t, granted, row.machineID)
			timing := testReceiveTiming()
			timing.alarmAfter, timing.alarmEvery = 2*time.Second, time.Hour
			stuckLease := testLeaseTiming()
			stuckLease.standbyPoll = 2 * time.Second
			stuckHandle, stuckReceived := recordingHandler()
			stuck := newReceiverRigVia(t, denied, granted, row.machineID, "pod-a", stuckHandle, timing, stuckLease)
			putLeaseRecord(t, granted, row.machineID, `{"holder":"pod-gone","boot":"0123456789abcdef","released":true,"subscribed":true,"unsettled":true}`)
			stuck.lease.now = clocktest.New(time.Now()).Now
			stuck.lease.Start(context.Background(), nil)
			stuck.receiver.Start(nil)
			waitFor(t, "pod-a to take the hand-back", func() bool {
				status := stuck.lease.Status()
				return status.Holding && status.Settle && status.HandBack()
			})
			stuck.awaitState(t, receivePreparing, 10*time.Second)

			if row.giveUp {
				waitFor(t, "pod-a to give the lease up", func() bool {
					return strings.Contains(stuck.logs.String(), "giving the listener lease up")
				})
			} else {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				stuck.receiver.Stop(ctx)
				cancel()
			}
			noneReceived(t, stuckReceived, time.Millisecond, "pod-a, which never subscribed")
			stuck.awaitRecord(t, "released, unsettled, with a stale binding and owing an ack wait", func(record leaseRecord) bool {
				return record.Holder == "pod-a" && record.Released && record.Unsettled && record.StaleBinding && record.AckWaitOwed
			})

			handle, received := recordingHandler()
			next := newReceiverRig(t, granted, row.machineID, "pod-b", handle, testReceiveTiming(), testLeaseTiming())
			next.lease.now = clocktest.New(time.Now()).Now
			next.lease.Start(context.Background(), nil)
			waitFor(t, "pod-b to take the released record", next.lease.Holding)
			if status := next.lease.Status(); !status.Settle || status.HandBack() {
				t.Fatalf("pod-b's lease = %+v, want settling and no hand-back candidate: pod-a's term never subscribed", status)
			}
			publishToTheDeadHolder(t, client, row.machineID, "older")
			next.receiver.Start(nil)
			must := next.logRecord(t, settleHoldLine, 10*time.Second)
			if must["cap"] != (consumerAckWait+settleMargin).String() || must["hand_back"] != false {
				t.Fatalf("pod-b's settle hold = %v, want the %s cap of a term owed an ack wait, not a hand-back", must, consumerAckWait+settleMargin)
			}
			next.awaitState(t, receiveActive, 10*time.Second)
			publishDurable(t, client, "newer")
			for _, want := range []string{"older", "newer"} {
				if message := awaitReceived(t, received, consumerAckWait+10*time.Second, "pod-b's "+want); message.data != want {
					t.Fatalf("pod-b delivered %q, want %q: the messages in the order they were published", message.data, want)
				}
			}
		})
	}
}

func TestOneDurableTakeoverFailureAlarmsOnceAtEachBound(t *testing.T) {
	for _, refused := range []bool{false, true} {
		t.Run(fmt.Sprintf("refused=%t", refused), func(t *testing.T) {
			t.Parallel()
			const subject = "refused.durable.delivery"
			timing := testReceiveTiming()
			timing.alarmAfter, timing.alarmEvery = 300*time.Millisecond, time.Second
			handle, _ := recordingHandler()
			var rig *receiverRig
			if refused {
				seed, public := testnats.User(t)
				_, uri := testnats.StartConfig(t, testnats.SubscribeGrantConfig(public, "_INBOX.>", "$KV.>"), []string{"-js"}, false)
				rig = newReceiverRigAs(t, uri, uri, seed, "alarm-refused", "pod-a", handle, timing, patientLeaseTiming())
				config := natsgo.ConsumerConfig{Durable: rig.consumer, DeliverSubject: subject}
				applyListenerConsumerPolicy(&config)
				if _, err := rig.client.JS().AddConsumer(bus.Stream, &config); err != nil {
					t.Fatalf("create the durable outside the subscription grant: %v", err)
				}
			} else {
				uri := testnats.URL(t)
				rig = newReceiverRig(t, uri, "alarm-bound", "pod-a", handle, timing, patientLeaseTiming())
				durableHeldElsewhere(t, uri, rig.consumer)
			}
			rig.lease.now = clocktest.New(time.Now()).Now
			rig.lease.Start(t.Context(), nil)
			rig.receiver.Start(nil)
			const wanted = 3
			testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the takeover alarm to reach its second repeat", func() bool {
				return durableAlarms(rig.logs) >= wanted
			})
			due := timing.alarmAfter
			for index, alarm := range durableAlarmRecords(rig.logs)[:wanted] {
				waited, _ := alarm["waited_ms"].(float64)
				if waited < float64(due.Milliseconds()) {
					t.Fatalf("takeover alarm %d came %v ms into the failure, before its bound of %s; want one alarm at each bound: %v",
						index+1, waited, due, durableAlarmRecords(rig.logs))
				}
				due = time.Duration(waited)*time.Millisecond + timing.alarmEvery - timing.durablePoll
			}
		})
	}
}

func TestAFirstFailureLateInALongTermWaitsItsOwnAlarmBound(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	timing := testReceiveTiming()
	timing.alarmAfter = time.Second
	timing.alarmEvery = 2 * time.Second
	leaseTiming := patientLeaseTiming()
	entered, released := make(chan struct{}), make(chan struct{})
	markEntered := sync.OnceFunc(func() { close(entered) })
	release := sync.OnceFunc(func() { close(released) })
	defer release()
	handle := func(ctx context.Context, msg *natsgo.Msg) {
		if string(msg.Data) == "block late in term" {
			markEntered()
			<-released
		}
		deliveryMessage{mode: durableDelivery, msg: msg, ctx: ctx}.finalize(false)
	}
	rig := newReceiverRig(t, uri, "box-late-term-alarm", "pod-a", handle, timing, leaseTiming)
	leaseClock := clocktest.New(time.Now())
	rig.lease.now = leaseClock.Now
	rig.lease.Start(context.Background(), rig.receiver.receiveUp)
	rig.receiver.Start(nil)
	activeAt := rig.awaitState(t, receiveActive, 10*time.Second)
	startEntry, err := rig.lease.bucket().Get(rig.lease.key)
	if err != nil {
		t.Fatalf("read the active lease record: %v", err)
	}
	testwait.WithinPolling(t, 10*time.Second, 20*time.Millisecond, "the active term to outlast the alarm bound", func() bool {
		entry, err := rig.lease.bucket().Get(rig.lease.key)
		return err == nil && entry.Revision() >= startEntry.Revision()+3 && time.Since(activeAt) > timing.alarmAfter
	})
	if alarms := durableAlarms(rig.logs); alarms != 0 {
		t.Fatalf("the healthy term alarmed %d times before any failure", alarms)
	}
	publishDurable(t, rig.client, "block late in term")
	testwait.Receive(t, "the handler to take the message", entered)
	failureAt := time.Now()
	leaseClock.Advance(leaseTiming.ttl - leaseTiming.margin)
	rig.lease.wake()
	testwait.WithinPolling(t, 10*time.Second, 10*time.Millisecond, "the late-term failure to alarm once its own bound runs out", func() bool {
		return durableAlarms(rig.logs) > 0
	})
	elapsed := time.Since(failureAt)
	alarm := durableAlarmRecords(rig.logs)[0]
	waited, _ := alarm["waited_ms"].(float64)
	if elapsed < timing.alarmAfter {
		t.Fatalf("the late-term failure alarmed %s after it began, before the %s alarm bound: %v", elapsed, timing.alarmAfter, alarm)
	}
	if waited < float64(timing.alarmAfter.Milliseconds()) || waited > float64(elapsed.Milliseconds()) {
		t.Fatalf("the late-term alarm waited %v ms, want at least %s and no more than the %s since the failure began: %v", waited, timing.alarmAfter, elapsed, alarm)
	}
	if !strings.Contains(fmt.Sprint(alarm["reason"]), errEndedHandlerWait.Error()) {
		t.Fatalf("the late-term alarm = %v, want reason %q", alarm, errEndedHandlerWait)
	}
}

func TestARefusalAnotherSendCouldHaveDrawnCountsTowardTheDurablesAlarmBoundAndADeniedOneDoesNot(t *testing.T) {
	t.Parallel()
	read := "$JS.API.CONSUMER.INFO." + bus.Stream + "." + bus.ListenerDurable("box-uncertain-read")
	uncertain := fmt.Errorf("bus: %w to %q: %w: nats: permissions violation: Permissions Violation for Publish to %q", bus.ErrPublishUncertain, read, bus.ErrPublishUnconfirmed, read)
	for _, row := range []struct {
		name    string
		err     error
		refused bool
	}{
		{name: "a read whose refusal another send could have drawn ran out of time", err: fmt.Errorf("read the durable consumer: %w: %w", uncertain, natsgo.ErrTimeout)},
		{name: "a subscribe whose claim's refusal another send could have drawn", err: fmt.Errorf("subscribe to the durable's deliver subject: %w", uncertain)},
		{name: "a refusal of the read itself", err: fmt.Errorf("read the durable consumer: bus: %w to %q: %w", bus.ErrPublishDenied, read, natsgo.ErrPermissionViolation), refused: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			logs := &cmdtest.LockedBuffer{}
			r := &durableReceiver{durableReceiverOptions: durableReceiverOptions{
				logger: logging.NewWithWriter("test", logs),
				timing: receiveConfig{alarmAfter: time.Second, alarmEvery: time.Hour},
			}}
			r.lease.Store(&lease{})
			if got := grantRefused(row.err); got != row.refused {
				t.Fatalf("grantRefused(%v) = %t, want %t", row.err, got, row.refused)
			}
			gaveUp := r.failed(time.Now().Add(-2*time.Second), row.err)
			r.mu.Lock()
			refused := r.failingRefused
			r.mu.Unlock()
			if refused != row.refused || gaveUp == row.refused || durableAlarms(logs) != 1 {
				t.Fatalf("a failure two seconds into a one-second alarm bound, %v, reported refused %t, gave the lease up %t and alarmed %d times; want refused %t, the lease given up %t and one alarm",
					row.err, refused, gaveUp, durableAlarms(logs), row.refused, !row.refused)
			}
		})
	}
}
