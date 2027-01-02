package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/id"
	"github.com/cybermonklabs/legion/internal/logging"
	"github.com/cybermonklabs/legion/internal/testkit/goroutinetest"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
)

func startRelayingReceiverRig(t *testing.T, uri, machineID, instance string, handle durableHandler) (*receiverRig, *sessionRelays) {
	t.Helper()
	leaseTiming := testLeaseTiming()
	leaseTiming.standbyPoll = 3 * time.Second
	rig := newReceiverRig(t, uri, machineID, instance, handle, testReceiveTiming(), leaseTiming)
	relays := &sessionRelays{
		delivery: &sessionDelivery{},
		logger:   logging.New("relay-ownership " + instance),
	}
	rig.receiver.relays = relays
	rig.lease.now = clocktest.New(time.Now()).Now
	rig.lease.Start(context.Background(), nil)
	rig.receiver.Start(nil)
	return rig, relays
}

// A lease lost between an unbound probe and the resubscribe that follows it leaves the pod not
// relaying: its term is over, and the resubscribe that reports success for a pod with no term
// elects nobody.
func TestALeaseLostBetweenAnUnboundProbeAndTheResubscribeLeavesThePodNotRelaying(t *testing.T) {
	uri := testnats.URL(t)
	const machineID = "box-relay-ownership-lost"
	handle, _ := recordingHandler()
	rig, relays := startRelayingReceiverRig(t, uri, machineID, "pod-a", handle)
	rig.awaitState(t, receiveActive, 10*time.Second)
	waitFor(t, "the pod receiving the durable to own its machine's session relays", relays.owned.Load)

	recreateListenerDurable(t, rig.client, rig.consumer)
	if err := rig.receiver.probe(context.Background()); !errors.Is(err, errDurableUnbound) {
		t.Fatalf("the probe of a recreated durable = %v, want errDurableUnbound", err)
	}

	rig.lease.GiveUp(rig.lease.Status().Term)
	waitFor(t, "pod-a to give the lease up", func() bool { return !rig.lease.Holding() })
	rig.awaitState(t, receiveStandby, 10*time.Second)
	if relays.owned.Load() {
		t.Fatal("the pod goes on relaying after its term ended")
	}

	if err := rig.receiver.resubscribe(context.Background()); err != nil {
		t.Fatalf("the rebuild's resubscribe on a pod with no term = %v, want nil", err)
	}
	probe := func() error { return rig.receiver.probe(context.Background()) }
	if err := rebuildListenerDependencies(context.Background(), rig.client, nil, probe, rig.receiver.resubscribe); err != nil {
		t.Fatalf("the self-health rebuild on a pod with no term: %v", err)
	}
	if relays.owned.Load() {
		t.Fatal("a pod with no term relays its machine's session consumers: it pulls every session's consumer beside the pod that holds the lease, and each ack-floor restart deletes the other's")
	}
}

// An unbound probe inside a live term leaves the holder relaying, whether or not a rebuild
// resubscribes after it: the durable's binding is repaired by the receive loop as well (repair),
// and a rebuild whose probe then finds the durable bound returns without resubscribing. Neither
// says anything about the term, which is what elects this pod.
func TestAnUnboundProbeInsideALiveTermLeavesTheHolderRelaying(t *testing.T) {
	uri := testnats.URL(t)
	const machineID = "box-relay-ownership-live"
	handle, _ := recordingHandler()
	rig, relays := startRelayingReceiverRig(t, uri, machineID, "pod-a", handle)
	rig.awaitState(t, receiveActive, 10*time.Second)
	waitFor(t, "control: the active holder to own its machine's session relays", relays.owned.Load)

	recreateListenerDurable(t, rig.client, rig.consumer)
	if err := rig.receiver.probe(context.Background()); !errors.Is(err, errDurableUnbound) {
		t.Fatalf("the probe of a recreated durable = %v, want errDurableUnbound", err)
	}
	if !relays.owned.Load() {
		t.Fatal("an unbound probe stopped the relays of a pod whose term is running")
	}

	if err := rig.receiver.resubscribe(context.Background()); err != nil {
		t.Fatalf("the repair's resubscribe: %v", err)
	}
	probe := func() error { return rig.receiver.probe(context.Background()) }
	if err := rebuildListenerDependencies(context.Background(), rig.client, nil, probe, rig.receiver.resubscribe); err != nil {
		t.Fatalf("the self-health rebuild of a repaired durable: %v", err)
	}
	if !relays.owned.Load() {
		t.Fatal("the holder relays nothing for the rest of its term after an unbound probe its own repair answered")
	}
	if !rig.lease.Holding() || rig.receiver.report().State != receiveActive {
		t.Fatalf("pod-a is no longer the holder receiving: lease held %v, state %s", rig.lease.Holding(), rig.receiver.report().State)
	}
}

func TestALeaseLossCancelsARebindBeforeItCanRecreateTheDurable(t *testing.T) {
	uri := testnats.URL(t)
	handle, _ := recordingHandler()
	rig, _ := startRelayingReceiverRig(t, uri, "box-rebind-lease-loss", "pod-a", handle)
	rig.awaitState(t, receiveActive, 10*time.Second)
	entered := make(chan struct{}, 1)
	before := observeBeforeBind
	observeBeforeBind = func(ctx context.Context) {
		entered <- struct{}{}
		<-ctx.Done()
	}
	defer func() { observeBeforeBind = before }()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- rig.receiver.resubscribe(ctx) }()
	defer cancel()
	testwait.Receive(t, "the rebind to enter its before-bind barrier", entered)

	rig.lease.GiveUp(rig.lease.Status().Term)
	rig.awaitState(t, receiveStandby, 10*time.Second)
	if err := rig.client.JS().DeleteConsumer(bus.Stream, rig.consumer); err != nil {
		t.Fatalf("delete the old durable while the process is standby: %v", err)
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("the standby's rebind still waits on the monitor instead of its receive term")
	}
	if _, err := rig.client.JS().ConsumerInfo(bus.Stream, rig.consumer); !errors.Is(err, natsgo.ErrConsumerNotFound) {
		t.Fatalf("a cancelled rebind must not create the durable: %v", err)
	}
}

func stepLeaseDown(t *testing.T, kv bus.KeyValue, l *lease) bool {
	t.Helper()
	putLease(t, kv, `{"holder":"pod-d","boot":"00000000000000dd"}`)
	l.step()
	return !l.Holding()
}

// A term canceled before begin must neither subscribe nor start the registered session's relay.
func TestATermEndedBetweenPrepareAndBeginStartsNoRelayRun(t *testing.T) {
	t.Parallel()
	relayRig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	relayRig.subscribe(t, consumerRegistration("ses_term_ended_before_begin_"+id.New(), "epoch-1"))
	var restarts atomic.Int32
	relayRig.deps.consumers.afterStoredRowRead = func() { restarts.Add(1) }

	handle, _ := recordingHandler()
	pod := newReceiverRig(t, relayRig.url, leaseTestMachine, "pod-a", handle, testReceiveTiming(), testLeaseTiming())
	clock := newFakeLeaseClock()
	held := newLease(pod.lease.kv, leaseTestMachine, "pod-a", productionLeaseConfig(), clock.now, logging.NewWithWriter(leaseTestMachine, pod.logs), nil)
	pod.receiver.lease.Store(held)
	pod.receiver.relays = relayRig.relays
	held.step()
	status := held.Status()
	if !status.Holding {
		t.Fatalf("pod-a did not take the lease: %+v", status)
	}
	info, _, err := attemptListenerDurable(context.Background(), pod.client, pod.consumer, durableReceivable, nil, "")
	if err != nil {
		t.Fatalf("create the durable: %v", err)
	}

	termCtx, endTerm := context.WithCancel(context.Background())
	if !stepLeaseDown(t, pod.lease.kv, held) {
		t.Fatal("pod-a's lease did not step down for the record another pod wrote")
	}
	endTerm()
	if err := pod.receiver.begin(termCtx, info.Config.DeliverSubject, 0, status.Term, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("begin receiving with a canceled term: %v, want context.Canceled", err)
	}

	if relayRig.relays.owned.Load() {
		t.Fatal("a term that ended before its receiving began elected this pod the relayer of its machine's session consumers: its relays restart each session's consumer on a pod whose lease another pod has taken")
	}
	if testwait.Holds(time.Second, testwait.Poll, func() bool { return restarts.Load() != 0 }) {
		t.Fatalf("%d relay restarts of a session's consumer began for a term that ended before its receiving began, want none", restarts.Load())
	}

	relayRig.relays.setOwned(endlessTerm())
	testwait.WithinPolling(t, 5*time.Second, testwait.Poll, "a live receive term to start the registered session's relay", func() bool {
		return restarts.Load() != 0
	})
}

// A relay run that reaches its restart after the lease stepped down does not restart the
// session's consumer: the lease ends the term a moment before the receive loop hears it and stops
// the relays (durableReceiver.end), and the restart checks the term just before its RestartAtFloor
// (sessionRelays.termContext). Here the step-down lands between the restart's read of the session's
// row and that call, with the term's context still live, as the receive loop has not heard it.
func TestARelayRestartAfterTheLeaseSteppedDownDoesNotRestartTheConsumer(t *testing.T) {
	t.Parallel()
	rig, run := newRestartableRun(t, "ses_restart_after_step_down_")
	kv := leaseBucket(t)
	clock := newFakeLeaseClock()
	held := testLease(kv, "pod-a", productionLeaseConfig(), clock.now)
	held.step()
	status := held.Status()
	if !status.Holding {
		t.Fatalf("pod-a did not take the lease: %+v", status)
	}
	rig.relays.term = &relayTerm{ctx: context.Background(), untilLoss: func() time.Duration { return held.UntilLoss(status.Term) }}
	steppedDown := false
	rig.deps.consumers.afterStoredRowRead = func() {
		if !steppedDown {
			steppedDown = stepLeaseDown(t, kv, held)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, pull, outcome := rig.relays.restart(ctx, run)
	rig.deps.consumers.afterStoredRowRead = nil
	if !steppedDown {
		t.Fatal("pod-a's lease did not step down inside the restart")
	}
	if pull != nil {
		pull.Stop()
		t.Fatal("a relay run that reached its restart after this pod's lease stepped down restarted the session's consumer and pulled it: two pods can restart one session's consumer at once")
	}
	if at := run.restartedAt.Load(); at != 0 {
		t.Fatalf("the restart recorded a restart at mark %d after the lease stepped down, want none", at)
	}
	if outcome != relayRetry {
		t.Fatalf("the restart's outcome is %d, want relayRetry (%d): the relay tries again while the session is still this listener's, and the term's end stops it", outcome, relayRetry)
	}
}

// A restart that starts just before the lease's loss deadline is cut off at it: the restart sends
// RestartAtFloor on a context that ends at that deadline (sessionRelays.termContext), the moment
// another pod may take the lease, so it sends the consumer no call after that and starts no pull.
// A call it had already sent can still land, which termContext's doc bounds. The
// session-consumer connection goes through a proxy that the restart's read of the session's row
// freezes, so the call waits with no answer until its context ends.
func TestARelayRestartStartedJustBeforeTheLeasesLossDeadlineIsCutOffAtIt(t *testing.T) {
	// Not parallel: the restart must end within 1 s of the loss deadline it times.
	server := testnats.URL(t)
	proxy := testnats.StartProxy(t, server)
	client, err := bus.ConnectOwningStream([]string{server}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	rig := newRelayRigUnownedOn(t, client, proxy.URL(), relayPauseFirst, relayPauseMax)
	t.Cleanup(proxy.Restore)
	sessionID := "ses_restart_at_loss_deadline_" + id.New()
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))

	kv := leaseBucket(t)
	clock := newFakeLeaseClock()
	held := testLease(kv, "pod-a", productionLeaseConfig(), clock.now)
	held.step()
	status := held.Status()
	if !status.Holding {
		t.Fatalf("pod-a did not take the lease: %+v", status)
	}
	const left = 500 * time.Millisecond
	clock.advance(leaseTTL - leaseMargin - left)
	if got := held.UntilLoss(status.Term); got != left {
		t.Fatalf("the lease's loss deadline is %s away, want %s", got, left)
	}
	rig.relays.term = &relayTerm{ctx: context.Background(), untilLoss: func() time.Duration { return held.UntilLoss(status.Term) }}
	var frozeAt time.Time
	var freeze sync.Once
	rig.deps.consumers.afterStoredRowRead = func() {
		freeze.Do(func() {
			proxy.Freeze()
			frozeAt = time.Now()
		})
	}

	type restarted struct {
		pull    *bus.SessionPull
		outcome relayOutcome
		at      time.Time
	}
	done := make(chan restarted, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*sessionConsumerCallTimeout)
		defer cancel()
		_, pull, outcome := rig.relays.restart(ctx, &relayRun{sessionID: sessionID})
		done <- restarted{pull: pull, outcome: outcome, at: time.Now()}
	}()
	const slack = time.Second
	select {
	case r := <-done:
		proxy.Restore()
		if r.pull != nil {
			r.pull.Stop()
			t.Fatal("a restart whose call had no answer before the lease's loss deadline pulled the session's consumer")
		}
		ran := r.at.Sub(frozeAt)
		if ran < left || ran > left+slack {
			t.Fatalf("a restart started %s before the lease's loss deadline ended %s after it started, want at that deadline: its context did not end there, so it acts on the consumer once another pod may hold the lease", left, ran)
		}
		if r.outcome != relayRetry {
			t.Fatalf("the restart's outcome is %d, want relayRetry (%d)", r.outcome, relayRetry)
		}
	case <-time.After(left + 2*slack):
		proxy.Restore()
		<-done
		t.Fatalf("a restart started %s before the lease's loss deadline was still running %s after it: its context did not end there, so it acts on the consumer once another pod may hold the lease", left, 2*slack)
	}
}

// A restart whose term ends after its RestartAtFloor landed, while it settles the consumer's
// filter, starts no pull: a pull starts only while the term is current (sessionRelays.pullBound),
// so the consumer the restart left is the next holder's to pull. The settle makes a second pass
// because a newer interest row lands under the restart, and the term's context ends inside that
// pass.
func TestARelayRestartWhoseTermEndsAfterItsRestartAtFloorStartsNoPull(t *testing.T) {
	t.Parallel()
	rig, run := newRestartableRun(t, "ses_term_ends_in_settle_")
	termCtx, endTerm := context.WithCancel(context.Background())
	defer endTerm()
	rig.relays.term = &relayTerm{ctx: termCtx}
	reads := 0
	rig.deps.consumers.afterStoredRowRead = func() {
		reads++
		switch reads {
		case 1:
			if _, err := rig.harness.registry.Upsert(store.Interest{SessionID: run.sessionID, MachineID: "test-machine"}, []string{"notifications.dispatch.issue.SETTLEEND.>"}); err != nil {
				t.Errorf("store a newer interest row for %s: %v", run.sessionID, err)
			}
		case 2:
			endTerm()
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, pull, outcome := rig.relays.restart(ctx, run)
	rig.deps.consumers.afterStoredRowRead = nil
	if reads < 2 {
		t.Fatalf("the restart read the session's row %d times, want its own read and its settle's corrective pass", reads)
	}
	if pull != nil {
		pull.Stop()
		t.Fatal("a restart whose term ended while it settled the consumer's filter started a pull of the consumer: this pod pulls it beside the pod that holds the lease next")
	}
	if run.restartedAt.Load() == 0 {
		t.Fatal("the restart recorded no restart, want the RestartAtFloor that landed before the term ended")
	}
	if outcome != relayRetry {
		t.Fatalf("the restart's outcome is %d, want relayRetry (%d)", outcome, relayRetry)
	}
}

// A relay restart that passed its term check before the standby decision sends the session's
// consumer nothing once the decision has cleared the term. A pod that started before its grant
// delivers with no lease: its relays serve a term with no loss deadline whose context is the
// receive loop's own, which the decision leaves live. When the grant arrives over another pod's
// live record, the join clears the relays' term (durableReceiver.joinTerm,
// sessionRelays.clearOwned), and the clear ends each act begun under the term at once, though
// the term's context lives on (sessionRelays.termContext, relayFence). The row holds the relay
// loop in its lookup of another session (relayLoopGate) before it registers the session, so the
// loop starts no relay of it and stops no run, and drives the restarts itself. It holds every
// answer the server sends on the session-consumer link (testnats.Proxy.FreezeServerReplies), so
// the restart, past its term check, sends RestartAtFloor's first consumer call and waits for its
// answer inside RestartAtFloor. The row clears the term there, with the term's context live. The
// clear cuts the restart off while the link still holds that answer: the restart logs its cut-off
// line, records no restart, starts no pull and answers relayRetry, and the context termContext
// gave an act before the clear has ended. Once the link answers again, the restart the relay makes
// next finds no term, and neither restart sends the session's consumer a call after the clear. A
// restart held only to the term's context goes on waiting for that answer, since the relays' clock
// that times its call budget is the row's and stands still, and once the link lets the answer
// through it records the restart and settles the filter: the pod would act on the consumer after
// another pod's record decided that it stands by. The row gives the clear the restart's own call
// budget (relayRestartCallBudget) of wall time to end the restart's call.
func TestARelayRestartThatPassedItsTermCheckBeforeTheStandbyDecisionSendsNothing(t *testing.T) {
	// Not parallel: it holds the relay loop (relayLoopGate), and it reads every goroutine's trace
	url := testnats.URL(t)
	link := testnats.StartProxy(t, url)
	client, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener's main connection: %v", err)
	}
	t.Cleanup(client.Close)
	var consumersClient *bus.Client
	dial := []bus.ConnectOption{bus.WithStartCheck(func(c *bus.Client) error {
		consumersClient = c
		return nil
	})}
	gate := &relayLoopGate{held: make(chan struct{}, 1)}
	rig := relayRigOver(t, newSessionConsumerRigWithConnections(t, client, url, link.URL(), nil, dial, session.WithSessionClock(gate.now)), link.URL(), relayPauseFirst, relayPauseMax, nil)
	t.Cleanup(link.Restore)
	t.Cleanup(gate.open)
	rig.relays.clock = clocktest.New(time.Now())
	termCtx, endTerm := context.WithCancel(context.Background())
	t.Cleanup(endTerm)
	rig.relays.setOwned(&relayTerm{ctx: termCtx})
	gate.shut()
	rig.relays.enqueue("ses_restart_before_standby_held_loop_"+id.New(), relayCheck, 0, relayConsumerFloor{})
	testwait.Receive(t, "the relay loop to read the session cache's clock in its lookup of a session", gate.held)
	sessionID := "ses_restart_before_standby_" + id.New()
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	name, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("no consumer name for %s", sessionID)
	}
	watcher := testnats.Connect(t, url)
	t.Cleanup(watcher.Close)
	var cleared atomic.Bool
	var callsMu sync.Mutex
	var before, after []string
	if _, err := watcher.Subscribe("$JS.API.CONSUMER.>", func(msg *natsgo.Msg) {
		if slices.Contains(strings.Split(msg.Subject, "."), name) {
			callsMu.Lock()
			if cleared.Load() {
				after = append(after, msg.Subject)
			} else {
				before = append(before, msg.Subject)
			}
			callsMu.Unlock()
		}
	}); err != nil {
		t.Fatalf("watch the consumer API: %v", err)
	}
	marker := "relay-test-marker." + id.New()
	markers := make(chan struct{}, 1)
	if _, err := watcher.Subscribe(marker, func(*natsgo.Msg) { markers <- struct{}{} }); err != nil {
		t.Fatalf("watch the marker: %v", err)
	}
	if err := watcher.Flush(); err != nil {
		t.Fatalf("flush the watcher: %v", err)
	}

	link.FreezeServerReplies()
	type restarted struct {
		pull    *bus.SessionPull
		outcome relayOutcome
	}
	run := &relayRun{sessionID: sessionID, resume: make(chan uint64, 1)}
	done := make(chan restarted, 1)
	go func() {
		_, pull, outcome := rig.relays.restart(testwait.Context(t), run)
		done <- restarted{pull: pull, outcome: outcome}
	}()
	testwait.Until(t, "the restart of session "+sessionID+" to wait inside RestartAtFloor for the answer to its consumer call", func() (string, bool) {
		callsMu.Lock()
		sent := slices.ContainsFunc(before, func(subject string) bool { return strings.HasPrefix(subject, "$JS.API.CONSUMER.INFO.") })
		callsMu.Unlock()
		if !sent {
			return "the server has no consumer call of the restart", false
		}
		if !restartWaitsInsideRestartAtFloor() {
			return "no restart waits inside RestartAtFloor", false
		}
		return "the restart waits for the answer to its consumer call", true
	})
	act, endAct, current := rig.relays.termContext(context.Background())
	if !current {
		t.Fatal("termContext answered no term current before the standby decision")
	}
	defer endAct()

	cleared.Store(true)
	rig.relays.clearOwned(nil)
	var first restarted
	select {
	case first = <-done:
	case <-time.After(relayRestartCallBudget()):
		t.Fatalf("the restart of session %s that passed its term check before the standby decision still waited for the answer to its consumer call %s after the decision cleared the term, the restart's own call budget: the clear did not end its call, and the restart acts on that answer once the link lets it through", sessionID, relayRestartCallBudget())
	}
	if first.pull != nil {
		first.pull.Stop()
	}
	const cutOff = "session relay restart cut off: this pod's receive term ended, or another pod may hold the machine's lease, before the restart was over; a call it had already sent can still land, and it tries again after its retry wait while the session is still this listener's"
	logs := rig.harness.logs.String()
	if cut := linesIn(logs, cutOff, map[string]any{"session_id": sessionID}); len(cut) != 1 {
		t.Fatalf("the restart of session %s that passed its term check before the standby decision logged %d cut-off lines while the link held the answer to its consumer call, want 1: the decision's clear did not end its call, which waits for that answer until its call budget (%s) and acts on it if it comes:\n%s", sessionID, len(cut), relayRestartCallBudget(), logs)
	}
	if at := run.restartedAt.Load(); at != 0 {
		t.Fatalf("the restart that passed its term check before the standby decision recorded a restart at mark %d, want none", at)
	}
	if first.pull != nil {
		t.Fatal("the restart that passed its term check before the standby decision started a pull")
	}
	if first.outcome != relayRetry {
		t.Fatalf("the restart that passed its term check before the standby decision answered %d, want relayRetry (%d)", first.outcome, relayRetry)
	}
	testwait.Receive(t, "the context termContext gave an act before the standby decision to end at it", act.Done())
	if termCtx.Err() != nil {
		t.Fatal("the term's context ended, want it live: the decision clears the term and leaves the receive loop's context running")
	}

	link.Restore()
	var next restarted
	testwait.Returns(t, "the restart of session "+sessionID+" after the standby decision to return", func() {
		_, next.pull, next.outcome = rig.relays.restart(testwait.Context(t), run)
	})
	if next.pull != nil {
		next.pull.Stop()
	}
	if err := consumersClient.Connection().Publish(marker, nil); err != nil {
		t.Fatalf("send the marker: %v", err)
	}
	testwait.Receive(t, "the marker sent after the restarts returned", markers)
	callsMu.Lock()
	sent := slices.Clone(after)
	callsMu.Unlock()
	if len(sent) != 0 {
		t.Fatalf("a restart that passed its term check before the standby decision, and the restart after it, sent the session's consumer %d calls once the decision had cleared the term, want none: %v", len(sent), sent)
	}
	if at := run.restartedAt.Load(); at != 0 {
		t.Fatalf("the restarts recorded a restart at mark %d after the standby decision, want none", at)
	}
	if next.pull != nil {
		t.Fatal("the restart after the standby decision started a pull")
	}
	if next.outcome != relayRetry {
		t.Fatalf("the restart after the standby decision answered %d, want relayRetry (%d)", next.outcome, relayRetry)
	}
}

func restartWaitsInsideRestartAtFloor() bool {
	return slices.ContainsFunc(goroutinetest.Traces(), func(trace string) bool {
		return strings.Contains(trace, ".(*SessionConsumers).RestartAtFloor(") &&
			strings.Contains(trace, relayMethodFrame("restart"))
	})
}

func consumerCounts(t *testing.T, rig *relayRig, sessionID string) (waiting, ackPending int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	info, err := rig.consumers.Info(ctx, sessionID)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", sessionID, err)
	}
	return info.NumWaiting, info.NumAckPending
}

func heldLongLease(t *testing.T, clock *fakeLeaseClock) (*lease, bus.KeyValue, uint64) {
	t.Helper()
	kv := leaseBucket(t)
	cfg := productionLeaseConfig()
	cfg.ttl = 30*time.Second + cfg.margin
	held := testLease(kv, "pod-a", cfg, clock.now)
	held.step()
	status := held.Status()
	if !status.Holding {
		t.Fatalf("pod-a did not take the lease: %+v", status)
	}
	return held, kv, status.Term
}

// The successor's relay reaches the wait itself, while the lease clock is still
// at its acquisition. A relay that skips the wait sends the frame before the clock moves.
func TestARelayWaitsForAReleasedHoldersSettleBeforeItsFirstRestart(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		released bool
	}{
		{name: "no former holder sends without a wait"},
		{name: "a released holder defers the first restart", released: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			const sessionID = "ses_relay_waits_for_former"
			leaseClock := newFakeLeaseClock()
			kv := leaseBucket(t)
			if row.released {
				putLease(t, kv, `{"holder":"pod-old","boot":"0011223344556677","released":true}`)
			}
			held := testLease(kv, "pod-next", productionLeaseConfig(), leaseClock.now)
			held.step()
			if status := held.Status(); !status.Holding {
				t.Fatalf("the successor did not take the lease: %+v", status)
			}
			rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
			entered := make(chan time.Duration, 1)
			var first sync.Once
			rig.relays.restartWait = func() time.Duration {
				remaining := relayRestartWait(held)
				first.Do(func() { entered <- remaining })
				return remaining
			}
			session := startSessionStandIn(t, rig.url, sessionID, nil)
			rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
			item, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
			rig.relays.setOwned(endlessTerm())

			if row.released {
				select {
				case wait := <-entered:
					if wait != relayFormerSettle {
						t.Fatalf("the successor's first restart waited %s, want %s", wait, relayFormerSettle)
					}
				case frame := <-session.frames:
					t.Fatalf("the successor sent %q before waiting for the former holder", frame.item.EventID)
				case <-time.After(5 * time.Second):
					t.Fatal("the successor did not reach its first restart")
				}
				session.none(t, 2*settlePoll)
				leaseClock.advance(relayFormerSettle)
			}
			requireFrames(t, session.collect(t, 1, 5*time.Second), item)
		})
	}
}

// A relay whose term ends unsubscribes its pull's inbox at once, so the server drops the pull
// request still waiting at the consumer and the next holder is its only puller (relayNATS): a
// message stored after that never reaches the old pod's pull, and the session takes it once, from
// the next holder, on its first delivery. The next holder restarts the consumer with nothing
// awaiting an ack, and such a restart updates the consumer in place and ends no waiting request
// of the old pod's: only the unsubscribe does. The old pod's term ends the way the lease ends it -
// another pod takes the record, the lease steps down and the receive loop's watcher ends the
// term's context - before the term's end reaches the relays (durableReceiver.end), so nothing but
// the term's end makes the run let go. Its pull request would otherwise wait out its 30 s.
//
// The bound on the delivery is 5 s. With the old pod's request gone, the next holder's is the one
// request waiting, so the server hands it the message as soon as it is stored, and the frame and
// its reply take milliseconds. A message handed to the old pod's request instead comes back only
// after the consumer's 60 s ack wait, since nothing restarts the consumer after the next holder's
// own restart.
func TestARelayUnsubscribesItsPullWhenItsTermEndsSoTheNextHolderTakesEachMessage(t *testing.T) {
	// Not parallel: the old pull must leave the consumer within 2 s of the term's end.
	old := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	next := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	sessionID := "ses_pull_unsubscribed_" + id.New()
	standIn := startSessionStandIn(t, old.url, sessionID, answerDone)
	old.subscribe(t, consumerRegistration(sessionID, "epoch-1"))

	clock := newFakeLeaseClock()
	held, kv, term := heldLongLease(t, clock)
	termCtx, endTerm := context.WithCancel(context.Background())
	defer endTerm()
	old.relays.setOwned(&relayTerm{ctx: termCtx, untilLoss: func() time.Duration { return held.UntilLoss(term) }})
	waitFor(t, "the old pod's pull request to wait at the session's consumer", func() bool {
		waiting, _ := consumerCounts(t, old, sessionID)
		return waiting == 1
	})

	if !stepLeaseDown(t, kv, held) {
		t.Fatal("pod-a's lease did not step down for the record another pod wrote")
	}
	endTerm()
	const gone = 2 * time.Second
	testwait.WithinPolling(t, gone, 10*time.Millisecond, "the old pod's pull request to leave the consumer after the term ended", func() bool {
		waiting, _ := consumerCounts(t, old, sessionID)
		return waiting == 0
	})

	next.relays.setOwned(endlessTerm())
	waitFor(t, "the next holder's pull request to wait at the session's consumer", func() bool {
		waiting, _ := consumerCounts(t, next, sessionID)
		return waiting == 1
	})
	item, seq := old.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	frame := standIn.collect(t, 1, 5*time.Second)[0]
	if frame.seq != seq || frame.item.EventID != item.EventID {
		t.Fatalf("the session took seq %d (event %s), want seq %d (event %s)", frame.seq, frame.item.EventID, seq, item.EventID)
	}
	if got, want := frame.listener(), strings.TrimSuffix(next.relays.replyPrefix, "."); got != want {
		t.Fatalf("the message was relayed by %s, want the next holder %s", got, want)
	}
	if delivered := frame.msg.Header.Get(bus.RelayHeaderDelivered); delivered != "1" {
		t.Fatalf("the next holder relayed delivery %s of the message, want its first: an earlier delivery went to the old pod's pull", delivered)
	}
	standIn.none(t, time.Second)
}

// A message that reaches a relay's pull after the relay's term ended is neither forwarded nor
// answered: the pull keeps it from the relay (bus.ConsumerBound), and nothing gives it back, since
// the hand-over's bound has run out too. The session takes it once, from the pod that holds the
// lease next, whose restart of the consumer at its ack floor hands the message to it again. The
// old pod's term ends by its lease's loss deadline passing on the fake clock, with the term's
// context still live: the pull's wait, which runs on the real clock and was timed to the 30 s then
// left, does not wake, so the run neither unsubscribes its pull nor is cancelled. That holds open
// the gap between a term's end and the unsubscribe that follows it (relayNATS), in which the old
// pod's pull request still waits at the consumer, so the server delivers the message to the old pod.
func TestARelayLeavesAMessageArrivingAfterItsTermEndedForTheNextHolder(t *testing.T) {
	// Not parallel: the old pull must take the message within the 1 s the row watches.
	old := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	sessionID := "ses_after_term_end_" + id.New()
	standIn := startSessionStandIn(t, old.url, sessionID, answerDone)
	old.subscribe(t, consumerRegistration(sessionID, "epoch-1"))

	clock := newFakeLeaseClock()
	held, _, term := heldLongLease(t, clock)
	old.relays.setOwned(&relayTerm{ctx: context.Background(), untilLoss: func() time.Duration { return held.UntilLoss(term) }})
	waitFor(t, "the old pod's pull request to wait at the session's consumer", func() bool {
		waiting, _ := consumerCounts(t, old, sessionID)
		return waiting == 1
	})

	clock.advance(30 * time.Second)
	if left := held.UntilLoss(term); left != 0 {
		t.Fatalf("pod-a's lease has %s left before its loss deadline, want none", left)
	}
	item, seq := old.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	select {
	case frame := <-standIn.frames:
		t.Fatalf("the old pod forwarded seq %d (event %s), which reached its pull after its term ended: the session takes it from this pod and again from the next holder, which the server delivers it to unacked", frame.seq, frame.item.EventID)
	case <-time.After(time.Second):
	}
	if _, ackPending := consumerCounts(t, old, sessionID); ackPending != 1 {
		t.Fatalf("%d of the consumer's messages await an ack, want the one the old pod's pull was delivered after its term ended and left unanswered", ackPending)
	}

	old.relays.clearOwned(nil)
	next := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	awaitSessionConsumerStored(t, old.harness.client.Conn, sessionID)
	next.relays.setOwned(endlessTerm())
	frame := standIn.collect(t, 1, 15*time.Second)[0]
	if frame.seq != seq || frame.item.EventID != item.EventID {
		t.Fatalf("the session took seq %d (event %s), want seq %d (event %s)", frame.seq, frame.item.EventID, seq, item.EventID)
	}
	if got, want := frame.listener(), strings.TrimSuffix(next.relays.replyPrefix, "."); got != want {
		t.Fatalf("the message was relayed by %s, want the next holder %s", got, want)
	}
	standIn.none(t, time.Second)
}

type answerCountingAcker struct {
	bus.SessionAcker
	answers atomic.Int32
}

func (a *answerCountingAcker) Ack() error {
	a.answers.Add(1)
	return a.SessionAcker.Ack()
}

func (a *answerCountingAcker) InProgress() error {
	a.answers.Add(1)
	return a.SessionAcker.InProgress()
}

func (a *answerCountingAcker) NakWithDelay(delay time.Duration) error {
	a.answers.Add(1)
	return a.SessionAcker.NakWithDelay(delay)
}

// A role message the relay pulled while its term was current, and judges (takeOverFrame) once the
// term has ended, is neither copied to the role's kept lane nor answered: its claim read, its
// copy and its ack or nak act for this pod, and the pod that holds the lease next may have
// restarted the session's consumer at its ack floor by then. The frame stays delivered and
// unanswered at the consumer, which hands it to that pod's relay, and the relay does not send it.
// No session claims the role, so a judgement under a current term would copy the frame and ack it.
func TestARoleFrameWhoseTakeOverIsReachedAfterTheTermEndedCopiesAndAcksNothing(t *testing.T) {
	t.Parallel()
	checkRoleFrameDuringTermChange(t, false)
}

func TestARoleFrameContinuesWhenTheRelayAdoptsALeaseWithinItsFence(t *testing.T) {
	t.Parallel()
	checkRoleFrameDuringTermChange(t, true)
}

func checkRoleFrameDuringTermChange(t *testing.T, adopt bool) {
	t.Helper()
	const role = "relay-term-ended"
	rig, run := newRestartableRun(t, "ses_take_over_after_term_")
	termCtx, endTerm := context.WithCancel(context.Background())
	defer endTerm()
	installTerm := func(term *relayTerm) {
		rig.relays.eventsMu.Lock()
		rig.relays.term = term
		rig.relays.fenceLocked(term)
		rig.relays.eventsMu.Unlock()
	}
	installTerm(&relayTerm{ctx: termCtx})
	var claimReads atomic.Int32
	setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{relayClaimRead: func(string) error {
		claimReads.Add(1)
		if adopt {
			installTerm(&relayTerm{ctx: termCtx, untilLoss: func() time.Duration { return time.Minute }})
		}
		return nil
	}})
	subject := contracts.LegacyAgentSubject(run.sessionID)
	item := listenerTestEnvelope(subject, "relay-after-term-"+id.New())
	item.Source = "dispatch"
	item.Role = role
	stored, err := rig.harness.client.JS().Publish(subject, marshalListenerEnvelope(t, item))
	if err != nil {
		t.Fatalf("store a role message on %s: %v", subject, err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, pull, outcome := rig.relays.restart(ctx, run)
	if pull == nil {
		t.Fatalf("the restart under a current term started no pull (outcome %d):\n%s", outcome, rig.harness.logs.String())
	}
	defer pull.Stop()
	msg, err := pull.Next(ctx)
	if err != nil || msg.StreamSeq != stored.Sequence {
		t.Fatalf("the pull handed out seq %d (%v), want the role message at %d", msg.StreamSeq, err, stored.Sequence)
	}
	acker := &answerCountingAcker{SessionAcker: msg.SessionAcker}
	msg.SessionAcker = acker

	if !adopt {
		endTerm()
	}
	taken := rig.relays.takeOverCheckedFrame(ctx, run.sessionID, "stream-1", msg, checkedStoredFrame(t, msg.Subject, msg.Data), nil)
	if adopt {
		copies := copiesOf(storedEnvelopes(t, rig.harness.client, bus.KeptRoleSubject(role)), item.EventID)
		if copies != 1 || acker.answers.Load() != 1 || claimReads.Load() != 1 || !taken.handled || !taken.ended {
			t.Fatalf("adoption within the same fence: copies=%d answers=%d reads=%d result=%+v; want one copy and one settled frame", copies, acker.answers.Load(), claimReads.Load(), taken)
		}
		return
	}
	if copies := copiesOf(storedEnvelopes(t, rig.harness.client, bus.KeptRoleSubject(role)), item.EventID); copies != 0 {
		t.Fatalf("the role's kept lane holds %d copies of a role message the relay judged after its term ended, want none: the judgement acted once the next holder may hold the session's consumer", copies)
	}
	if answers := acker.answers.Load(); answers != 0 {
		t.Fatalf("the relay answered the consumer %d times for a role message it judged after its term ended, want none", answers)
	}
	if reads := claimReads.Load(); reads != 0 {
		t.Fatalf("the relay read the role's claim %d times for a role message it judged after its term ended, want none", reads)
	}
	if !taken.handled {
		t.Fatal("the relay left a role message it judged after its term ended to be sent to the session, which holds no claim on its role")
	}
	if taken.ended {
		t.Fatal("the relay reported a role message it left unanswered after its term ended as ended, so its refusals would end there though the session's next relay is handed it again")
	}
	if _, ackPending := consumerCounts(t, rig, run.sessionID); ackPending != 1 {
		t.Fatalf("%d of the consumer's messages await an ack, want the role message the relay left unanswered", ackPending)
	}
}
