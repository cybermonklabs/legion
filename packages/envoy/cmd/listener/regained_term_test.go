package main

import (
	"context"
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestARegainedTermKnowsWhetherAnotherPodHeldTheLeaseBetween(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_regained_term"
	const heldByB = `{"holder":"pod-b","boot":"00000000000000bb","acquisition_id":"b1","deliver_subject":"deliver-to-pod-b"}`
	const releasedByB = `{"holder":"pod-b","boot":"00000000000000bb","acquisition_id":"b1","deliver_subject":"deliver-to-pod-b","released":true}`
	podB := &natsgo.ConsumerInfo{Config: natsgo.ConsumerConfig{DeliverSubject: "deliver-to-pod-b"}}
	for _, row := range []struct {
		name   string
		loses  func(t *testing.T, r *regainedTermRig) (holder *natsgo.ConsumerInfo)
		branch string
		source string
	}{
		{
			name: "another pod held it and released it", branch: bindBranchHolder, source: bindReadLease,
			loses: func(t *testing.T, r *regainedTermRig) *natsgo.ConsumerInfo {
				r.givesUp(t)
				r.put(t, heldByB)
				r.awaitActive(t, "pod-b")
				r.takeFrom = serverNow(t, r.client)
				r.put(t, releasedByB)
				return podB
			},
		},
		{
			name: "another pod held it and its record expired", branch: bindBranchHolder, source: bindReadLease,
			loses: func(t *testing.T, r *regainedTermRig) *natsgo.ConsumerInfo {
				r.givesUp(t)
				r.put(t, heldByB)
				r.awaitActive(t, "pod-b")
				r.takeFrom = serverNow(t, r.client)
				r.clock.Advance(r.timing.ttl)
				return podB
			},
		},
		{
			name: "another pod held it, and this pod's next term ended before its relays took the bind", branch: bindBranchHolder, source: bindReadLease,
			loses: func(t *testing.T, r *regainedTermRig) *natsgo.ConsumerInfo {
				r.givesUp(t)
				r.put(t, heldByB)
				r.awaitActive(t, "pod-b")
				other := connectReleasedBuild(t, r.uri, r.consumer, "")
				if err := other.start(); err != nil {
					t.Fatalf("take the durable without a lease: %v", err)
				}
				awaitPushBound(t, other.client, r.consumer, true, "the other subscriber's binding to stand")
				r.takeFrom = serverNow(t, r.client)
				r.put(t, releasedByB)
				r.awaitState(t, receiveAwaitingBinding, 10*time.Second)
				r.takeTo = serverNow(t, r.client)
				unbound := r.lease.Status().Term
				r.lease.GiveUp(unbound)
				r.awaitState(t, receiveStandby, 10*time.Second)
				bustest.Close(t, other.client)
				awaitPushBound(t, r.client, r.consumer, false, "the durable to lose the other subscriber's binding")
				r.takesBack(t)
				return podB
			},
		},
		{
			name: "a build without a lease took the durable", branch: bindBranchHolder, source: bindReadConsumerInfo,
			loses: func(t *testing.T, r *regainedTermRig) *natsgo.ConsumerInfo {
				other := r.givesUpTo(t, (*releasedBuild).start)
				held := r.durable(t)
				r.awaitState(t, receiveAwaitingBinding, 10*time.Second)
				bustest.Close(t, other.client)
				return held
			},
		},
		{
			name: "a subscriber without a lease took the durable on a subject of its own", branch: bindBranchHolder, source: bindReadConsumerInfo,
			loses: func(t *testing.T, r *regainedTermRig) *natsgo.ConsumerInfo {
				r.givesUpTo(t, (*releasedBuild).bindElsewhere)
				return r.durable(t)
			},
		},
		{
			name: "nobody held it", branch: bindBranchSame, source: bindReadConsumerInfo,
			loses: func(t *testing.T, r *regainedTermRig) *natsgo.ConsumerInfo {
				r.givesUp(t)
				awaitPushBound(t, r.client, r.consumer, false, "the durable to lose pod-a's binding")
				held := r.durable(t)
				r.takesBack(t)
				return held
			},
		},
		{
			name: "nobody held it, and the server still shows the pod's own old subscription", branch: bindBranchSame, source: bindReadConsumerInfo,
			loses: func(t *testing.T, r *regainedTermRig) *natsgo.ConsumerInfo {
				r.keepSubscription(t)
				held := r.durable(t)
				r.clock.Advance(r.timing.ttl)
				return held
			},
		},
		{
			name: "the record before is unreadable, and the server still shows a subscription on the pod's own subject", branch: bindBranchHolder, source: bindReadConsumerInfo,
			loses: func(t *testing.T, r *regainedTermRig) *natsgo.ConsumerInfo {
				old, held := r.takesBackAfter(t, func() { r.put(t, "not a lease record") })
				r.awaitState(t, receiveAwaitingBinding, 10*time.Second)
				old.Close()
				return held
			},
		},
		{
			name: "the record before is gone, and the server still shows a subscription on the pod's own subject", branch: bindBranchHolder, source: bindReadConsumerInfo,
			loses: func(t *testing.T, r *regainedTermRig) *natsgo.ConsumerInfo {
				_, held := r.takesBackAfter(t, func() {
					if err := r.leases(t).Purge(bus.ListenerLeaseKey(regainedTermBox)); err != nil {
						t.Fatalf("remove the lease record: %v", err)
					}
				})
				return held
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := startRegainedTermRig(t, testnats.URL(t), "pod-a")
			first := r.awaitBind(t, nil)
			if got := first.branch(); got != bindBranchNone {
				t.Fatalf("the process's first bind has branch %q, want %q", got, bindBranchNone)
			}
			r.relays.looks.look(sessionID, consumerLook{by: lookRestart, start: bus.SessionConsumerStart{Name: "consumer", CreatedAt: time.Now()}})
			if !r.relays.looks.remembers(sessionID) {
				t.Fatal("the plant did not take: the listener holds no look at the session")
			}
			epoch := r.relays.bindings.holderEpoch()

			r.takeFrom = serverNow(t, r.client)
			holder := row.loses(t, r)
			second := r.awaitBind(t, first)
			r.awaitState(t, receiveActive, 10*time.Second)
			r.requireBind(t, 2, second, row.branch, holder, row.source)

			moves := row.branch == bindBranchHolder
			if got := second.countsMove(time.Time{}, 0); got != moves {
				t.Errorf("a relay that the regained term starts counts a binding move: %t, want %t", got, moves)
			}
			if got := r.relays.bindings.holderEpoch() != epoch; got != moves {
				t.Errorf("the marks made before the other holder end: %t, want %t", got, moves)
			}
			if got := r.relays.looks.remembers(sessionID); got == moves {
				t.Errorf("the listener remembers its look at the session: %t, want %t", got, !moves)
			}
		})
	}
}

func TestARegainedTermWithItsOldSubscriptionShownStartsRelaysWithNoMove(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_regained_same"
	rig := newOutcomeRig(t)
	r := startTermRigOf(t, rig, "pod-a")
	first := r.awaitBind(t, nil)
	r.awaitState(t, receiveActive, 10*time.Second)
	standIn := startSessionStandIn(t, rig.url, sessionID, answerByPrefix)
	rig.register(t, sessionID)
	before, _ := storeAs(t, rig.relayRig, sessionID, "done-")
	requireFrames(t, standIn.receive(t, 1), before)

	r.keepSubscription(t)
	held := r.durable(t)
	r.takeFrom = serverNow(t, r.client)
	r.clock.Advance(r.timing.ttl)
	second := r.awaitBind(t, first)
	bind := r.requireBind(t, 2, second, bindBranchSame, held, bindReadConsumerInfo)
	start := awaitRelayRecords(t, r.lines, relayEventStart, map[string]any{"session_id": sessionID, "bind_id": bind["bind_id"]}, 1)[0]
	requireGainStart(t, start, bind["bind_id"], nil, false)
	after, _ := storeAs(t, rig.relayRig, sessionID, "done-")
	requireFrames(t, standIn.receive(t, 1), after)
	requireCounts(t, rig.met, outcomeCounts{moveSeries(moveBinding): 0, moveSeries(moveMachine): 0})
}

func TestALeaseNamesThePodBetweenUntilTheRelaysTakeTheBind(t *testing.T) {
	t.Parallel()
	kv := leaseBucket(t)
	clock := newFakeLeaseClock()
	config := productionLeaseConfig()
	l := testLease(kv, "pod-a", config, clock.now)
	l.step()
	if status := l.Status(); !status.Holding || status.Between == nil || !status.Between.unread {
		t.Fatalf("a first lease = %+v, want it held after a holder that no record names", status)
	}
	putLease(t, kv, `{"holder":"pod-b","boot":"00000000000000bb","acquisition_id":"b1","deliver_subject":"deliver-to-pod-b","released":true}`)
	l.step()
	l.step()
	taken := l.Status()
	if !taken.Holding || taken.Between == nil || taken.Between.deliverSubject != "deliver-to-pod-b" {
		t.Fatalf("the lease taken after pod-b = %+v, want it held and pod-b named", taken)
	}

	l.Subscribed(taken.Term)
	clock.advance(config.ttl)
	for range 3 {
		l.step()
	}
	resumed := l.Status()
	if !resumed.Holding || resumed.Term == taken.Term {
		t.Fatalf("the plant did not take: the lease = %+v, want a later term than %d", resumed, taken.Term)
	}
	if resumed.Between != taken.Between {
		t.Errorf("a term that ended before the relays took its bind leaves %+v, want pod-b still named", resumed.Between)
	}
	l.relayedAfter(&leaseBetween{})
	if l.Status().Between != taken.Between {
		t.Error("an older bind took a newer holder's record")
	}
	l.relayedAfter(resumed.Between)
	if between := l.Status().Between; between != nil {
		t.Errorf("the lease still names %+v once the relays took the bind", between)
	}
}

func TestATermThatEndsBeforeItsBindKeepsWhatWasMarkedSince(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_term_without_bind"
	const releasedBy = `{"holder":"pod-%[1]s","boot":"00000000000000%[1]s%[1]s","acquisition_id":"%[1]s1","deliver_subject":"deliver-to-pod-%[1]s","released":true}`
	holder := &bindEvidenceHolder{}
	kv := leaseBucket(t)
	l := testLease(kv, "pod-a", productionLeaseConfig(), newFakeLeaseClock().now)
	l.heldBetween = holder.heldBetween
	takesAfter := func(pod string) {
		t.Helper()
		putLease(t, kv, fmt.Sprintf(releasedBy, pod))
		l.step()
		l.step()
		if status := l.Status(); !status.Holding || status.Between == nil || status.Between.deliverSubject != "deliver-to-pod-"+pod {
			t.Fatalf("the lease taken after pod-%s = %+v, want it held and that pod named", pod, status)
		}
	}
	met := metrics.New()
	marks := &relayMoveMarks{epoch: holder.holderEpoch}
	gaps := &gapNotices{epoch: holder.holderEpoch, delivery: &sessionDelivery{outcomes: newDeliveryOutcomes(met)}}
	term := func() *bindAcquisition {
		acquisition := holder.acquire()
		acquisition.underLease(l.Status().Between, func(*natsgo.ConsumerInfo) bool { return false })
		return acquisition
	}
	binds := func() {
		acquisition := term()
		acquisition.bound("deliver-to-pod-a")
		l.relayedAfter(acquisition.between)
	}
	start := func() string {
		return judgeMove(marks.take(sessionID, holder.holderEpoch()), holder.evidence(), bus.SessionConsumerStart{}).kind
	}
	l.step()
	binds()

	takesAfter("b")
	marks.cacheChanged(sessionID)
	gaps.registrationBegins(sessionID)
	gaps.registrationEnds(sessionID, true, 1)
	term().discard()
	binds()
	if got := start(); got != moveMachine {
		t.Errorf("a session that came from another machine once this pod had taken the lease back counts a %q move, want %q", got, moveMachine)
	}
	gaps.frameSent(sessionID, true)
	if got := seriesValue(t, met, gapSeries); got != 1 {
		t.Errorf("a gap that a registration answered once this pod had taken the lease back, and the next frame told, counts %g notices, want 1", got)
	}

	marks.cacheChanged(sessionID)
	takesAfter("c")
	binds()
	if got := start(); got != moveBinding {
		t.Errorf("a session marked before a later pod held the lease counts a %q move, want %q", got, moveBinding)
	}
}

func TestAPodsFirstTermNamesOnlyAHolderTheServerStillShowsBound(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		killed bool
		branch string
	}{
		{name: "the pod before it stopped cleanly", branch: bindBranchNone},
		{name: "the pod before it was killed, and its subscription still shows", killed: true, branch: bindBranchHolder},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			before := startRegainedTermRig(t, uri, "pod-b")
			before.awaitBind(t, nil)
			before.awaitState(t, receiveActive, 10*time.Second)
			subject := before.durable(t).Config.DeliverSubject
			if row.killed {
				before.keepSubscription(t)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			before.receiver.Stop(ctx)
			if row.killed {
				before.put(t, fmt.Sprintf(`{"holder":"pod-b","boot":"00000000000000bb","acquisition_id":"b1","subscribed":true,"deliver_subject":%q}`, subject))
			}
			held := awaitDurableInfo(t, before.client, before.consumer, row.killed)
			r := startRegainedTermRig(t, uri, "pod-a")
			if row.killed {
				r.awaitActive(t, "pod-b")
				r.clock.Advance(r.timing.ttl)
			}
			first := r.awaitBind(t, nil)
			r.requireBind(t, 1, first, row.branch, held, bindReadConsumerInfo)
			if got := first.countsMove(time.Time{}, 0); got != row.killed {
				t.Errorf("a first bind counts a move of a new consumer: %t, want %t", got, row.killed)
			}
			if r.relays.bindings.holderEpoch() == 0 {
				t.Error("a mark made before the other pod's term ended still stands")
			}
		})
	}
}

func TestAPodsFirstTermCountsTheMoveFromThePodBeforeAndNotAnOlderMark(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_first_term_mark"
	before := newOutcomeRig(t)
	next := outcomeRigOver(newRelayRigUnownedOnAs(t, relayRigClient(t, before.url), before.url, relayPauseFirst, relayPauseMax, nil))
	first := startTermRigOf(t, before, "pod-a")
	first.awaitState(t, receiveActive, 10*time.Second)
	r := startTermRigOf(t, next, "pod-c")
	r.awaitActive(t, "pod-a")

	registeredElsewhere(t, before, sessionID)
	registeredElsewhere(t, next, sessionID)
	standIn := startSessionStandIn(t, before.url, sessionID, answerByPrefix)
	next.register(t, sessionID)
	if !moveMarked(next, sessionID) {
		t.Fatalf("UNKNOWN: the registration of %s at the standby set no mark for the move from %s", sessionID, elsewhereMachine)
	}
	item, _ := storeAs(t, before.relayRig, sessionID, "done-")
	requireFrames(t, standIn.receive(t, 1), item)
	info := sessionConsumerInfo(t, before.harness.client, sessionID)
	if info.Delivered.Consumer == 0 {
		t.Fatalf("UNKNOWN: the consumer that the first pod relayed reads %+v, want a delivered message", info)
	}

	r.takeFrom = serverNow(t, r.client)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	first.receiver.Stop(ctx)
	bind := r.requireBind(t, 1, r.awaitBind(t, nil), bindBranchNone, r.unbound(t), bindReadConsumerInfo)
	start := awaitRelayRecords(t, r.lines, relayEventStart, map[string]any{"session_id": sessionID, "bind_id": bind["bind_id"]}, 1)[0]
	requireGainStart(t, start, bind["bind_id"], nil, true)
	requireCounts(t, next.met, outcomeCounts{moveSeries(moveBinding): 1, moveSeries(moveMachine): 0})
}

const regainedTermBox = "box-regained-term"

func (r *regainedTermRig) unbound(t *testing.T) *natsgo.ConsumerInfo {
	t.Helper()
	info := r.durable(t)
	return &natsgo.ConsumerInfo{Created: info.Created, Config: natsgo.ConsumerConfig{DeliverSubject: info.Config.DeliverSubject}}
}

type regainedTermRig struct {
	*receiverRig
	relays           *sessionRelays
	clock            *clocktest.Fake
	timing           leaseConfig
	uri              string
	log              *relayLog
	lines            *cmdtest.LockedBuffer
	processStart     time.Time
	takeFrom, takeTo time.Time
}

func startRegainedTermRig(t *testing.T, uri, instance string) *regainedTermRig {
	t.Helper()
	relays := &sessionRelays{delivery: &sessionDelivery{}, logger: logging.New("regained-term"), bindings: &bindEvidenceHolder{}}
	relays.looks.relays = func(string) (bool, relayCancelReason, uint64) { return true, relayCancelUnknown, 0 }
	return startTermRig(t, uri, instance, relays)
}

func startTermRigOf(t *testing.T, rig *outcomeRig, instance string) *regainedTermRig {
	t.Helper()
	return startTermRig(t, rig.url, instance, rig.relays)
}

func startTermRig(t *testing.T, uri, instance string, relays *sessionRelays) *regainedTermRig {
	t.Helper()
	handle, _ := recordingHandler()
	r := &regainedTermRig{clock: clocktest.New(time.Now().Add(-time.Hour)), timing: testLeaseTiming(), uri: uri, relays: relays}
	r.receiverRig = newReceiverRig(t, uri, regainedTermBox, instance, handle, testReceiveTiming(), r.timing)
	r.log, r.lines = newTestRelayLog(t)
	relays.setLog(r.log)
	relays.bindings.log = r.log
	r.processStart = serverNow(t, r.client)
	r.takeFrom = r.processStart
	relays.bindings.started(r.processStart)
	r.receiver.relays, r.receiver.bindings = relays, relays.bindings
	r.lease.now, r.lease.heldBetween = r.clock.Now, relays.bindings.heldBetween
	r.lease.Start(context.Background(), nil)
	r.receiver.Start(nil)
	return r
}

func (r *regainedTermRig) requireBind(t *testing.T, n int, bind *bindEvidence, branch string, holder *natsgo.ConsumerInfo, source string) map[string]any {
	t.Helper()
	record := awaitRelayRecords(t, r.lines, relayEventBind, nil, n)[n-1]
	to := r.takeTo
	if to.IsZero() {
		to = serverNow(t, r.client)
	}
	requireBindRecord(t, r.log, record, branch, bind.deliverSubject, holder, r.processStart, r.takeFrom, to, source)
	return record
}

func (r *regainedTermRig) durable(t *testing.T) *natsgo.ConsumerInfo {
	t.Helper()
	info, err := r.client.JS().ConsumerInfo(bus.Stream, r.consumer)
	if err != nil {
		t.Fatalf("read the durable: %v", err)
	}
	return info
}

func (r *regainedTermRig) keepSubscription(t *testing.T) (old *natsgo.Conn) {
	t.Helper()
	old = testnats.Connect(t, r.uri)
	if _, err := old.Subscribe(r.durable(t).Config.DeliverSubject, func(*natsgo.Msg) {}); err != nil {
		t.Fatalf("keep the old subscription: %v", err)
	}
	if err := old.Flush(); err != nil {
		t.Fatalf("send the old subscription: %v", err)
	}
	return old
}

func (r *regainedTermRig) put(t *testing.T, record string) {
	t.Helper()
	putLeaseRecord(t, r.uri, regainedTermBox, record)
}

func (r *regainedTermRig) givesUp(t *testing.T) {
	t.Helper()
	r.lease.GiveUp(r.lease.Status().Term)
	r.awaitState(t, receiveStandby, 10*time.Second)
	leases := r.leases(t)
	testwait.Eventually(t, "pod-a's lease record to say that it is released", func() bool {
		entry, err := leases.Get(bus.ListenerLeaseKey(regainedTermBox))
		return err == nil && recordOf(entry).Released
	})
}

func (r *regainedTermRig) leases(t *testing.T) natsgo.KeyValue {
	t.Helper()
	kv, err := r.client.JS().KeyValue(bus.ListenerStateBucket)
	if err != nil {
		t.Fatalf("open the listener state bucket: %v", err)
	}
	return kv
}

func (r *regainedTermRig) givesUpTo(t *testing.T, take func(*releasedBuild) error) *releasedBuild {
	t.Helper()
	r.givesUp(t)
	other := connectReleasedBuild(t, r.uri, r.consumer, "")
	awaitPushBound(t, other.client, r.consumer, false, "the durable to lose pod-a's binding")
	if err := take(other); err != nil {
		t.Fatalf("take the durable without a lease: %v", err)
	}
	awaitPushBound(t, other.client, r.consumer, true, "the other subscriber's binding to stand")
	r.takesBack(t)
	return other
}

func (r *regainedTermRig) takesBackAfter(t *testing.T, loseRecord func()) (old *natsgo.Conn, held *natsgo.ConsumerInfo) {
	t.Helper()
	old, held = r.keepSubscription(t), r.durable(t)
	r.givesUp(t)
	loseRecord()
	r.takesBack(t)
	return old, held
}

func (r *regainedTermRig) takesBack(t *testing.T) {
	t.Helper()
	testwait.Eventually(t, "pod-a to take the lease back", func() bool {
		if r.lease.Status().Holding {
			return true
		}
		r.clock.Advance(2 * r.timing.standbyPoll)
		return false
	})
}

func (r *regainedTermRig) awaitActive(t *testing.T, instance string) {
	t.Helper()
	waitFor(t, "pod-a to read the lease of "+instance, func() bool { return r.lease.Status().ActiveInstance == instance })
}

func (r *regainedTermRig) awaitBind(t *testing.T, after *bindEvidence) (evidence *bindEvidence) {
	t.Helper()
	waitFor(t, "pod-a to bind the durable and take its sessions over", func() bool {
		evidence = r.relays.bindings.evidence()
		return evidence != nil && evidence != after && r.relays.owned.Load()
	})
	return evidence
}
