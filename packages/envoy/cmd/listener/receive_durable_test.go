package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/listenertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

// A pod that cannot prepare its durable and has no other pod to give the lease to tries again: a
// sole lease holder gives the lease up at the alarm bound and takes it back once no other pod has,
// and a listener without a lease, the machine's one deliverer, keeps retrying and answers /healthz
// 503 unhealthy past the bound, so its runtime counts it unready.
func TestAPodThatCannotPrepareItsDurableAloneTriesAgain(t *testing.T) {
	// Not parallel: the alarm must follow /healthz's 503 within 1 s.
	timing := testReceiveTiming()
	timing.alarmAfter, timing.alarmEvery = 5*time.Second, time.Millisecond
	t.Run("sole holder", func(t *testing.T) {
		granted, denied := consumerInfoUnansweredNATS(t, "box-stuck-alone")
		handle, _ := recordingHandler()
		leaseTiming := testLeaseTiming()
		rig := newReceiverRigVia(t, denied, granted, "box-stuck-alone", "pod-a", handle, timing, leaseTiming)
		leaseClock := clocktest.New(time.Now())
		rig.lease.now = leaseClock.Now
		rig.lease.Start(context.Background(), nil)
		rig.receiver.Start(nil)
		waitFor(t, "pod-a to release its lease", func() bool {
			return strings.Contains(rig.logs.String(), "listener lease released")
		})
		rig.awaitLeaseReads(t, "pod-a's lease to read the record it released")
		leaseClock.Advance(2 * leaseTiming.standbyPoll)
		waitFor(t, "pod-a to give its lease up and take it again", func() bool {
			status := rig.lease.Status()
			return status.Term >= 2 && status.Holding
		})
		if alarms := durableAlarmRecords(rig.logs); len(alarms) != 1 || !strings.Contains(fmt.Sprint(alarms[0]["reason"]), "read the durable consumer") {
			t.Fatalf("pod-a's alarms: %v, want one at ERROR whose reason names the failed read", alarms)
		}
		if status := rig.lease.Status(); status.How != leaseTakenReleased {
			t.Fatalf("pod-a's second term: %+v, want taken from the record it released", status)
		}
	})
	t.Run("without a lease", func(t *testing.T) {
		_, denied := consumerInfoUnansweredNATS(t, "box-stuck-unleased")
		client, err := bus.ConnectOwningStream([]string{denied}, bus.WithReplicas(1), bus.WithName("receive-test without a lease"))
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		logs := &cmdtest.LockedBuffer{}
		handle, _ := recordingHandler()
		receiver := newDurableReceiver(durableReceiverOptions{
			client:    client,
			consumer:  bus.ListenerDurable("box-stuck-unleased"),
			undecided: newUndecidedMessages(&firstReadiness{}),
			handle:    handle,
			refused:   func(err error) { t.Errorf("refused the durable: %v", err) },
			logger:    logging.NewWithWriter("box-stuck-unleased", logs),
			timing:    timing,
		})
		receiver.Start(nil)
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			receiver.Stop(ctx)
			client.Close()
			if t.Failed() {
				t.Logf("log:\n%s", logs.String())
			}
		})
		get := healthzFor(t, client, receiver)
		var code int
		var body map[string]any
		waitFor(t, "/healthz to report the failing durable", func() bool {
			code, body = get()
			return code != http.StatusOK
		})
		if code != http.StatusServiceUnavailable || body["status"] != "unhealthy" || body["receive"] != receivePreparing.String() ||
			!strings.Contains(fmt.Sprint(body["error"]), "read the durable consumer") {
			t.Fatalf("/healthz once the durable read has failed past the bound = %d %v, want 503 unhealthy, receive %q and an error naming the failed read",
				code, body, receivePreparing.String())
		}
		testwait.WithinPolling(t, time.Second, 50*time.Millisecond, "the alarm", func() bool { return durableAlarms(logs) > 0 })
		if alarms := durableAlarmRecords(logs); len(alarms) != 1 || !strings.Contains(fmt.Sprint(alarms[0]["reason"]), "read the durable consumer") {
			t.Fatalf("alarms: %v, want one at ERROR whose reason names the failed read", alarms)
		}
		if state := receiver.report().State; state != receivePreparing {
			t.Fatalf("the receive loop is %s, want it still preparing the durable", state)
		}
	})
}

// Every durable an earlier listener created filters on its build's stream subjects. The holder
// corrects it to the consumer policy's filter, every subject, and it goes on delivering what is
// published afterwards on every subject the stream stores. nats-server 2.10 accepts an update that
// clears a push durable's filter instead, and then delivers nothing published after it.
func TestADurableFilteredOnTheStreamSubjectsDeliversEverySubjectOnceCorrected(t *testing.T) {
	uri := testnats.URL(t)
	const machineID = "box-filtered"
	consumer := bus.ListenerDurable(machineID)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	if _, err := client.JS().AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable:        consumer,
		DeliverSubject: natsgo.NewInbox(),
		FilterSubjects: bus.StreamSubjects(),
		AckPolicy:      natsgo.AckExplicitPolicy,
		AckWait:        60 * time.Second,
	}); err != nil {
		t.Fatalf("create the filtered durable: %v", err)
	}

	handle, received := recordingHandler()
	rig := startReceiverRigOnHeldLeaseClock(t, uri, machineID, "pod-a", handle, testReceiveTiming(), testLeaseTiming())
	rig.awaitState(t, receiveActive, 10*time.Second)
	info, err := client.JS().ConsumerInfo(bus.Stream, consumer)
	if err != nil || info.Config.FilterSubject != consumerFilterAll || len(info.Config.FilterSubjects) != 0 {
		t.Fatalf("the corrected durable: %+v %v, want the filter %q alone", info, err, consumerFilterAll)
	}

	want := map[string]bool{}
	for _, pattern := range bus.StreamSubjects() {
		if bus.StreamFilterLaneOf(pattern) != "" {
			continue
		}
		subject := strings.ReplaceAll(strings.ReplaceAll(pattern, ">", "regression"), "*", "x")
		if _, err := client.JS().Publish(subject, []byte(subject)); err != nil {
			t.Fatalf("publish on %s: %v", subject, err)
		}
		want[subject] = true
	}
	for range len(want) {
		message := awaitReceived(t, received, 5*time.Second, "the corrected durable")
		if !want[message.data] {
			t.Fatalf("the corrected durable delivered %q twice or unpublished", message.data)
		}
		delete(want, message.data)
	}
}

// A standby's self-health probe has no durable to check: it stays healthy, and the monitor keeps
// the standby up however long it waits, well past the three intervals after which a terminal
// failure would end it. /healthz answers it 200 healthy, as a standby naming the active pod.
func TestAStandbyOutlivesThreeSelfHealthIntervals(t *testing.T) {
	uri := testnats.URL(t)
	const machineID = "box-standby"
	handle, _ := recordingHandler()
	startReceiverRigOnHeldLeaseClock(t, uri, machineID, "pod-a", handle, testReceiveTiming(), testLeaseTiming()).awaitState(t, receiveActive, 10*time.Second)
	standby := startReceiverRigOnHeldLeaseClock(t, uri, machineID, "pod-b", handle, testReceiveTiming(), testLeaseTiming())
	waitFor(t, "the standby to observe pod-a renew its lease", func() bool {
		status := standby.lease.Status()
		return status.Ready && status.ActiveInstance == "pod-a"
	})

	registry, err := store.Open(t.Context(), bustest.Fixture(standby.client.Conn), store.WithReplicas(1))
	if err != nil {
		t.Fatalf("open interest registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	sessions, err := session.OpenSessionRegistry(t.Context(), standby.client.Conn, session.WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	if err := registry.WaitForCacheReady(t.Context()); err != nil {
		t.Fatalf("wait for the interest copy: %v", err)
	}
	if err := sessions.WaitForCacheReady(t.Context()); err != nil {
		t.Fatalf("wait for the session copy: %v", err)
	}
	caches := listenerCaches(registry, sessions, nil, nil)
	logs := &cmdtest.LockedBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var terminated atomic.Bool
	done := make(chan struct{})
	const interval = 50 * time.Millisecond
	const probes = 15
	start := time.Now()
	fake := clocktest.New(start)
	probe := func() error { return standby.receiver.probe(ctx) }
	go func() {
		defer close(done)
		runSelfHealthMonitor(ctx, fake, logging.NewWithWriter("test", logs),
			func() error { return checkSelfHealth(caches, nil, probe, nil) },
			func(err error) bool { return isUnrecoverableSelfHealthFailure(err, standby.client, caches) },
			standby.client.Connected,
			func() error {
				return rebuildListenerDependencies(ctx, standby.client, caches, probe, standby.receiver.resubscribe)
			},
			func() { terminated.Store(true) },
			interval, 3)
	}()
	for tick := 1; tick <= probes+1; tick++ {
		due := start.Add(time.Duration(tick) * interval)
		testwait.Until(t, fmt.Sprintf("the standby monitor to arm tick %d", tick), func() ([]time.Time, bool) {
			select {
			case <-done:
				t.Fatalf("the self-health monitor stopped before tick %d:\n%s", tick, logs.String())
			default:
			}
			armed := fake.Armed()
			for _, at := range armed {
				if at.Equal(due) {
					return armed, true
				}
			}
			return armed, false
		})
		if tick <= probes {
			fake.Set(due)
		}
	}
	cancel()
	testwait.Receive(t, "the standby monitor to stop after cancellation", done)
	if terminated.Load() {
		t.Fatal("the self-health monitor terminated a standby")
	}
	if strings.Contains(logs.String(), "self-health probe failed") {
		t.Fatalf("a standby failed its self-health probe:\n%s", logs.String())
	}
	if state := standby.receiver.report().State; state != receiveStandby {
		t.Fatalf("the standby's receive loop is %s", state)
	}

	subscribeRoleLane(t, standby.client)
	var state atomic.Pointer[listenerDeps]
	state.Store(&listenerDeps{client: standby.client, roleLane: standby.client, registry: registry, sessions: sessions, caches: caches, receiver: standby.receiver})
	code, body := serveHealthz(&state)
	if code != http.StatusOK || body["status"] != "healthy" || body["role"] != "standby" || body["active_instance"] != "pod-a" {
		t.Fatalf("the standby's /healthz = %d %v, want 200 healthy, role standby, active_instance pod-a", code, body)
	}
	if _, ok := body["num_pending"]; ok {
		t.Fatalf("the standby's /healthz reports the durable's lag: %v", body)
	}
}

// The holder whose connection the bus replaces (nats.go gave up on it) subscribes again on the new
// connection, and keeps delivering.
func TestTheHolderReceivesOnAConnectionTheBusReplaced(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	handle, received := recordingHandler()
	rig := startReceiverRigOnHeldLeaseClock(t, uri, "box-replaced", "pod-a", handle, testReceiveTiming(), testLeaseTiming())
	rig.awaitState(t, receiveActive, 10*time.Second)
	closed := rig.client.Conn
	closed.Close()
	waitFor(t, "the subscription to move onto the replacement connection", func() bool {
		report := rig.receiver.report()
		return rig.receiver.clientConn.Load() != closed && report.State == receiveActive && report.SubscriptionValid
	})
	publisher := testnats.Connect(t, uri)
	t.Cleanup(publisher.Close)
	js, err := publisher.JetStream()
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	if _, err := js.Publish(receiveTestSubject, []byte("after the replacement")); err != nil {
		t.Fatalf("publish: %v", err)
	}
	if message := awaitReceived(t, received, 10*time.Second, "the holder"); message.data != "after the replacement" {
		t.Fatalf("the holder received %q", message.data)
	}
}

func noLeaseConfig(user string) string {
	return bucketDeniedConfig(user, bus.ListenerStateBucket)
}

// A listener whose NATS user lacks the grant for the listener state bucket does not exit: it logs
// one ERROR naming the bucket and the grant, runs without a lease as the machine's one deliverer,
// delivers, and says in /healthz that the lease is unavailable.
func TestAListenerWithoutTheLeaseGrantDeliversWithoutALease(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	_, uri := testnats.StartConfig(t, noLeaseConfig(public), []string{"-js"}, false)
	listenertest.Provision(t, uri, []string{bus.NkeySeedEnvVar + "=" + seed})
	held := cmdtest.HoldPort(t)
	listener := &listenerProcess{port: held.Port}
	cmd := exec.Command(cmdtest.Build(t, "envoy-listener"))
	cmd.Env = []string{
		"PORT=" + strconv.Itoa(listener.port),
		"ENVOY_LISTEN_HOST=127.0.0.1",
		"ENVOY_MACHINE_ID=box-ungranted",
		"NATS_URLS=" + uri,
		"NATS_NKEY_SEED=" + seed,
		"ENVOY_API_TOKEN=" + listenerTestToken,
	}
	held.Pass(cmd, "ENVOY_LISTEN_FD")
	listener.Process = cmdtest.Start(t, "the listener box-ungranted", cmd)
	listener.waitHealthy(t)

	unavailable := func(record map[string]any) bool { return record["level"] == "ERROR" }
	if got := countRecords(listener, "listener lease unavailable: the NATS user lacks the grant for KV bucket envoy_listener; delivering without a lease", unavailable); got != 1 {
		t.Fatalf("the listener logged the missing grant %d times at ERROR, want once:\n%s", got, listener.Output.String())
	}
	status, answer := callListener(t, listener.port, http.MethodGet, "/healthz", "")
	var health map[string]any
	_ = json.Unmarshal([]byte(answer), &health)
	if status != http.StatusOK || health["role"] != "active" || health["lease"] != listenerwire.LeaseUnavailable {
		t.Fatalf("/healthz without the grant = %d %v, want 200, role active, lease %q", status, health, listenerwire.LeaseUnavailable)
	}

	topic := "notifications.github.acme.ungranted.pr.1"
	publisher, err := bus.Connect([]string{uri}, bus.WithEnvironment(func(name string) (string, bool) {
		if name == "NATS_NKEY_SEED" {
			return seed, true
		}
		return "", false
	}))
	if err != nil {
		t.Fatalf("connect the publisher: %v", err)
	}
	t.Cleanup(publisher.Close)
	standIn := startSessionStandInOn(t, publisher.Conn, "ses_ungranted", answerDone)
	registerThroughListener(t, listener, listenerwire.SubscribeRequest{
		SessionID: "ses_ungranted", Topics: []string{topic}, Title: "ungranted", Dir: "/test/ses_ungranted",
		SelfSubscribed: true, Host: "box-ungranted",
		Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "ungranted-" + id.New()},
	})
	item := newEnvelope("github", topic, "pull request 1 was opened")
	publish(t, publisher, item)
	if frame := standIn.collect(t, 1, 15*time.Second)[0]; frame.item.EventID != item.EventID {
		t.Fatalf("the frame relayed to ses_ungranted carries event %s, want %s", frame.item.EventID, item.EventID)
	}
	if listener.Cmd.ProcessState != nil {
		t.Fatalf("the listener exited:\n%s", listener.Output.String())
	}
}

func TestALapsedHolderDoesNotAnswerHealthy(t *testing.T) {
	uri := testnats.URL(t)
	const machineID = "box-lapsed-health"
	handle, _ := recordingHandler()
	leaseLink := startListenerRelay(t, uri)
	leaseTiming := patientLeaseTiming()
	active := newReceiverRigVia(t, uri, leaseLink.relayed, machineID, "pod-a", handle, testReceiveTiming(), leaseTiming)
	leaseClock := clocktest.New(time.Now())
	active.lease.now = leaseClock.Now
	active.lease.step()
	active.receiver.Start(nil)
	active.awaitState(t, receiveActive, 10*time.Second)
	get := healthzFor(t, active.client, active.receiver)
	if code, body := get(); code != http.StatusOK || body["status"] != "healthy" || body["role"] != "active" {
		t.Fatalf("the holder's /healthz = %d %v, want 200 healthy, role active", code, body)
	}

	active.receiver.mu.Lock()
	lapsed := active.receiver.term
	active.receiver.mu.Unlock()
	leaseClock.Advance(leaseTiming.ttl - leaseTiming.margin)
	testwait.Receive(t, "the lapsed holder's term to end", lapsed.stopped)
	if status := active.lease.Status(); status.Holding || status.ActiveInstance != "pod-a" || status.FailingReason != "" {
		t.Fatalf("control: the lapsed holder's lease = %+v, want it not held, its own record current and no failure reported", status)
	}
	if code, body := get(); code != http.StatusOK || body["status"] != "degraded" || body["role"] != "standby" || body["active_instance"] != "pod-a" {
		t.Fatalf("/healthz while the current record names the pod whose lease lapsed = %d %v, want 200 degraded, role standby, active_instance pod-a", code, body)
	}

	thaw := leaseLink.freeze()
	t.Cleanup(thaw)
	active.lease.Start(context.Background(), nil)
	testwait.WithinPolling(t, 30*time.Second, 50*time.Millisecond, "pod-a's lease to lapse, ending its term", func() bool {
		return strings.Contains(active.logs.String(), "listener lease lapsed")
	})
	active.awaitState(t, receiveStandby, 10*time.Second)
	leaseClock.Advance(leaseTiming.margin)
	testwait.Eventually(t, "the lapsed holder's record to stop counting as current", func() bool {
		return active.lease.Status().ActiveInstance == ""
	})
	code, body := get()
	if code != http.StatusOK || body["status"] != "degraded" || body["role"] != "standby" || body["active_instance"] != nil {
		t.Fatalf("a lapsed holder's /healthz = %d %v, want 200 degraded, role standby and no current holder", code, body)
	}
}
