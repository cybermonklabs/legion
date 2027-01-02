//go:build testhooks

package main

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestADeregistrationDuringARelaysRestartLeavesNoConsumer(t *testing.T) {
	t.Parallel()
	rig, _, sessionID, _, _, _ := sessionWithAHeldFrame(t, "ses_relay_deregistered_")
	reached, release := make(chan struct{}), make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	t.Cleanup(free)
	reach := sync.OnceFunc(func() { close(reached) })
	rig.deps.consumers.consumers.SetRequeueHold(func(context.Context) error {
		reach()
		<-release
		return nil
	})
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	testwait.Receive(t, "the relay's restart to stand between its two updates of the consumer", reached)
	rig.deregisterWithoutWaiting(t, sessionID, "")
	deleted, ctx := make(chan bool, 1), testwait.Context(t)
	go func() { deleted <- rig.deps.consumers.deletes.wait(ctx) }()
	locks := &rig.deps.consumers.locks
	testwait.Until(t, "the deregistration's delete to wait for the restart, or to end beside it", func() (int, bool) {
		users := lockUsers(locks, sessionID)
		return users, users == 2 || len(deleted) > 0
	})
	free()
	if !testwait.Receive(t, "the deregistration's delete to end", deleted) {
		t.Fatal("the deregistration's delete was still running at the shared give-up")
	}
	testwait.Returns(t, "the relay's restart to end", func() { rig.relays.stop(testwait.Context(t)) })
	rig.requireNoConsumer(t, sessionID)
}

func failCreates(t *testing.T, rig *relayRig, sessionID string, n int) <-chan struct{} {
	t.Helper()
	name, _ := bus.SessionConsumerName(sessionID)
	failed := make(chan struct{}, n)
	var mu sync.Mutex
	left := n
	consumers := rig.deps.consumers.consumers
	consumers.SetCreateFault(func(consumer string) error {
		mu.Lock()
		defer mu.Unlock()
		if consumer != name || left == 0 {
			return nil
		}
		left--
		failed <- struct{}{}
		return errCreateFault
	})
	t.Cleanup(func() { consumers.SetCreateFault(nil) })
	leavePullRequest(t, rig, sessionID)
	return failed
}

func TestAListenersStopDuringARelaysRestartSkipsNoMessage(t *testing.T) {
	t.Parallel()
	ending := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	sessionID := "ses_relay_stopped_" + id.New()
	topic := "notifications.github.o." + id.New() + ".push"
	standIn := startSessionStandIn(t, ending.url, sessionID, answerDone)
	ending.subscribe(t, consumerRegistration(sessionID, "epoch-1", topic))
	unseen, unseenSeq := ending.storeEvent(t, topic)
	pullAsAnEndedListener(t, ending, sessionID, unseenSeq)
	awaitSessionConsumerStored(t, ending.harness.client.Conn, sessionID)
	leavePullRequest(t, ending, sessionID)

	stopped, ctx := make(chan struct{}), testwait.Context(t)
	stop := sync.OnceFunc(func() {
		go func() {
			defer close(stopped)
			ending.relays.stop(ctx)
		}()
		<-ending.relays.ctx.Done()
	})
	ending.deps.consumers.consumers.SetDeleteAnswerFault(func(string) error {
		stop()
		return nil
	})
	ending.relays.setOwned(endlessTerm())
	testwait.Receive(t, "the listener's stop to end its relays", stopped)
	requireNoConsumer(t, ending.consumers, sessionID)

	next := newRelayRigUnownedOn(t, relayRigClient(t, ending.url), ending.url, relayPauseFirst, relayPauseMax)
	next.relays.setOwned(endlessTerm())
	next.subscribe(t, consumerRegistration(sessionID, "epoch-2", topic))
	later, _ := next.storeEvent(t, topic)
	requireFrames(t, standIn.receive(t, 1), unseen)
	requireFrames(t, standIn.receive(t, 1), later)
}

func TestSessionConsumerRestartWhoseCreateFailsRecreatesTheConsumerAtTheFloor(t *testing.T) {
	t.Parallel()
	rig, fake, sessionID, standIn, held, floor := sessionWithAHeldFrame(t, "ses_create_failed_")
	agent := contracts.LegacyAgentSubject(sessionID)

	failed := failCreates(t, rig, sessionID, 2)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	awaitCreateFailure(t, failed)
	requireNoConsumer(t, rig.consumers, sessionID)
	missed := []contracts.Envelope{held}
	for range 3 {
		item, _ := rig.storeEvent(t, agent)
		missed = append(missed, item)
	}
	first := fake.Now().Add(relayRetryFirst)
	fake.AwaitArmedAt(t, "the relay's first retry after the failed create", first)
	fake.Set(first)
	awaitCreateFailure(t, failed)
	requireNoConsumer(t, rig.consumers, sessionID)
	second := first.Add(2 * relayRetryFirst)
	fake.AwaitArmedAt(t, "the relay's second retry after the failed create", second)
	fake.Set(second)

	requireFrames(t, standIn.receive(t, len(missed)), missed...)
	rig.noneThroughMarker(t, standIn, sessionID)
	info, err := rig.consumers.Info(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read the consumer the relay created again: %v", err)
	}
	if info.Config.OptStartSeq != floor+1 {
		t.Fatalf("the relay created the consumer again at %d, want the floor's next sequence %d", info.Config.OptStartSeq, floor+1)
	}
}

func TestSessionConsumerRegistrationWhileARestartLeftNoConsumerCreatesItAtTheFloor(t *testing.T) {
	t.Parallel()
	rig, fake, sessionID, standIn, held, floor := sessionWithAHeldFrame(t, "ses_registered_in_gap_")
	agent := contracts.LegacyAgentSubject(sessionID)

	failed := failCreates(t, rig, sessionID, 1)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	awaitCreateFailure(t, failed)
	requireNoConsumer(t, rig.consumers, sessionID)
	backlog := []contracts.Envelope{held}
	for range 3 {
		item, _ := rig.storeEvent(t, agent)
		backlog = append(backlog, item)
	}
	retry := fake.Now().Add(relayRetryFirst)
	fake.AwaitArmedAt(t, "the relay's first retry before the next heartbeat", retry)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	info, err := rig.consumers.Info(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read the consumer the registration created: %v", err)
	}
	if info.Config.OptStartSeq != floor+1 {
		t.Fatalf("the registration created the consumer at %d, want the floor's next sequence %d, not the stream's end", info.Config.OptStartSeq, floor+1)
	}

	requireFrames(t, standIn.receive(t, len(backlog)), backlog...)
	rig.noneThroughMarker(t, standIn, sessionID)
}

func TestARelayThatFindsItsConsumerGoneCountsTheSessionWhileItsCreateFromAMarkFails(t *testing.T) {
	t.Parallel()
	for _, fails := range []int{0, 2} {
		t.Run(fmt.Sprintf("the create fails %d times", fails), func(t *testing.T) {
			t.Parallel()
			m := startConsumerToMiss(t)
			m.settle(t)
			failed := failCreates(t, m.relayRig, m.sessionID, fails)
			mark := mustJSON(t, bus.SessionResumeRecord{Floor: m.floor, StreamID: m.streamID(t), Restart: "the mark of a cut restart"})
			if _, err := m.harness.client.JS().Publish(bus.SessionResumeSubject(m.sessionID), mark); err != nil {
				t.Fatalf("store the mark of a restart that another listener cut before its create: %v", err)
			}
			if fails > 0 {
				m.finds++
			}
			awaitSessionConsumerStored(t, m.harness.client.Conn, m.sessionID)
			if err := m.harness.client.JS().DeleteConsumer(bus.Stream, fixedConsumerName(t, m.sessionID)); err != nil {
				t.Fatalf("delete the consumer of %s under its pull, as the cut restart did: %v", m.sessionID, err)
			}
			awaitLines(t, m.relayRig, "session relay pull ended; restarting at the ack floor", m.sessionID, 1)
			at := m.fake.Now().Add(relayRetryFirst)
			m.stored = nil
			for range 2 {
				item, _ := m.storeEvent(t, m.agent)
				m.stored = append(m.stored, item)
			}
			m.fake.AwaitArmedAt(t, "the relay's retry after its pull ended", at)
			m.fake.Set(at)
			retry := 2 * relayRetryFirst
			for range fails {
				awaitCreateFailure(t, failed)
				awaitCounts(t, m.met, outcomeCounts{consumerMissingMetric: 1, sessionsWithoutConsumerMetric: 1})
				at = at.Add(retry)
				m.fake.AwaitArmedAt(t, "the relay's retry after its create from the mark failed", at)
				m.fake.Set(at)
				retry *= 2
			}
			m.requireRelayed(t)
		})
	}
}

func TestARelayThatFindsItsConsumerGoneAgainFromAMarkLooksForItForTheWholeBoundOfThatLoss(t *testing.T) {
	t.Parallel()
	var gate *loopGate
	m := startMissingConsumer(t, func(relays *sessionRelays) { gate = newLoopGate(t, relays) })
	for index := range 3 {
		lookForConsumer(t, m.fake, m.missed, index)
	}
	m.fake.AwaitArmedAt(t, "the relay's fourth look for its missing consumer", m.missed.Add(missingConsumerLooks[3]))
	gate.holdLoop(t, m.relays)
	m.registerAgain(t)
	awaitCounts(t, m.met, outcomeCounts{consumerMissingMetric: 1, sessionsWithoutConsumerMetric: 0})
	awaitSessionConsumerStored(t, m.harness.client.Conn, m.sessionID)
	failed := failCreates(t, m.relayRig, m.sessionID, 1)
	record := func(restart string) {
		t.Helper()
		if _, err := m.harness.client.JS().Publish(bus.SessionResumeSubject(m.sessionID), mustJSON(t, bus.SessionResumeRecord{Floor: m.floor, StreamID: m.streamID(t), Restart: restart})); err != nil {
			t.Fatalf("store the resume record of %s: %v", m.sessionID, err)
		}
	}
	record("the mark of a restart that another listener cut before its create")
	if err := m.harness.client.JS().DeleteConsumer(bus.Stream, fixedConsumerName(t, m.sessionID)); err != nil {
		t.Fatalf("delete the consumer the registration made for %s, as the cut restart did: %v", m.sessionID, err)
	}
	found := m.fake.Now()
	gate.release()
	awaitCreateFailure(t, failed)
	retry := found.Add(2 * relayRetryFirst)
	m.fake.AwaitArmedAt(t, "the relay's retry after its create from the mark failed", retry)
	requireCounts(t, m.met, outcomeCounts{consumerMissingMetric: 2, sessionsWithoutConsumerMetric: 1})
	record("")
	m.fake.Set(retry)
	for _, look := range []time.Duration{4 * relayRetryFirst, 8 * relayRetryFirst, 16 * relayRetryFirst, 32 * relayRetryFirst, 32*relayRetryFirst + relayRetryMax, 32*relayRetryFirst + 2*relayRetryMax, relayMissingBound} {
		at := found.Add(look)
		m.fake.AwaitArmedAt(t, fmt.Sprintf("the relay's look %s after the restart that found the consumer gone again", look), at)
		m.fake.Set(at)
	}
	m.awaitRelayEnded(t)
	m.requirePauses(t, 1)
}

func TestARestartThatMakesTheConsumerItFoundGoneCountsTheSessionWithOneWhileItsFilterIsHeld(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	rig := newRelayRigUnownedOn(t, relayRigClient(t, url), url, relayPauseFirst, relayPauseMax)
	met := metrics.New()
	rig.relays.delivery.consumerCounts = newSessionConsumerCounts(met)
	sessionID := "ses_found_gone_filter_held_" + id.New()
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	ctx := testwait.Context(t)
	streamID, err := rig.consumers.StreamID(ctx)
	if err != nil {
		t.Fatalf("read the stream's identity: %v", err)
	}
	if _, err := rig.harness.client.JS().Publish(bus.SessionResumeSubject(sessionID), mustJSON(t, bus.SessionResumeRecord{StreamID: streamID, Restart: "the mark of a cut restart"})); err != nil {
		t.Fatalf("store the mark of a restart that another listener cut before its create: %v", err)
	}
	if err := rig.harness.client.JS().DeleteConsumer(bus.Stream, fixedConsumerName(t, sessionID)); err != nil {
		t.Fatalf("delete the consumer of %s, as the cut restart did: %v", sessionID, err)
	}
	var once sync.Once
	rig.deps.consumers.consumers.SetInfoFault(func(string) error {
		once.Do(func() {
			if err := interestBucket(t, rig.sessionConsumerRig).Delete(sessionID); err != nil {
				t.Errorf("lose %s's interest row under the restart: %v", sessionID, err)
			}
		})
		return nil
	})
	t.Cleanup(func() { rig.deps.consumers.consumers.SetInfoFault(nil) })
	_, pull, outcome := rig.relays.restart(ctx, &relayRun{sessionID: sessionID, resume: make(chan uint64, 1)})
	if pull != nil || outcome != relayRetry {
		t.Fatalf("control: the restart = pull %v, outcome %v; want no pull and a retry, its filter held for the missing interest row", pull, outcome)
	}
	if _, err := rig.consumers.Info(ctx, sessionID); err != nil {
		t.Fatalf("control: the consumer the restart made from the mark: %v", err)
	}
	requireCounts(t, met, outcomeCounts{consumerMissingMetric: 0, sessionsWithoutConsumerMetric: 0})
}

const relayRestartCutOff = "session relay restart cut off: this pod's receive term ended, or another pod may hold the machine's lease, before the restart was over; a call it had already sent can still land, and it tries again after its retry wait while the session is still this listener's"

func finishAsAnEndedListener(t *testing.T, rig *relayRig, sessionID string, seq uint64) {
	t.Helper()
	ctx := testwait.Context(t)
	info, err := rig.consumers.Info(ctx, sessionID)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", sessionID, err)
	}
	ended, err := rig.consumers.Pull(ctx, sessionID, info.Name, nil)
	if err != nil {
		t.Fatalf("pull as the listener that ends: %v", err)
	}
	defer ended.Stop()
	msg, err := ended.Next(ctx)
	if err != nil || msg.StreamSeq != seq {
		t.Fatalf("the ending listener pulled %d, %v; want %d", msg.StreamSeq, err, seq)
	}
	if err := msg.Ack(); err != nil {
		t.Fatalf("ack %d as the session's answer through the listener that ends: %v", seq, err)
	}
}

// A relay restart cut between its resume record and its create, at the old pod's loss deadline or
// by the end of its term, leaves the session with no consumer and that record. The pod that holds
// the lease next never served the session and holds no start of its own. Its relay makes the
// consumer from the record at once (bus.SessionConsumers.RestartAtFloor), so, with no
// registration, the session gets each message once and in stream order, within the core's 15 s of
// the take-over or of the message's sending, whichever is later, and no message it had finished.
// A relay that waits for the session's next registration instead looks for the consumer for 2 minutes
// (relayMissingBound) and then pauses until the heartbeat, up to 90 s later. The control's restart
// is not cut.
func TestARelayRestartCutBeforeItsCreateIsFinishedByTheNextHolderWithinTheBound(t *testing.T) {
	t.Parallel()
	const bound = 15 * time.Second
	for _, row := range []struct {
		name string
		cut  string
	}{
		{name: "control: the restart is not cut"},
		{name: "cut at the old pod's loss deadline", cut: "deadline"},
		{name: "cut by the end of the old pod's term", cut: "term"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			old := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
			sessionID := "ses_cut_restart_" + id.New()
			agent := contracts.LegacyAgentSubject(sessionID)
			standIn := startSessionStandIn(t, old.url, sessionID, answerDone)
			old.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
			awaitSessionConsumerStored(t, old.harness.client.Conn, sessionID)
			_, finishedSeq := old.storeEvent(t, agent)
			finishAsAnEndedListener(t, old, sessionID, finishedSeq)
			awaitAcked(t, old.consumers, sessionID, finishedSeq)
			held, heldSeq := old.storeEvent(t, agent)
			pullAsAnEndedListener(t, old, sessionID, heldSeq)
			awaitAckState(t, old.consumers, sessionID, 1, finishedSeq)
			leavePullRequest(t, old, sessionID)

			clock := newFakeLeaseClock()
			lease := testLease(leaseBucket(t), "pod-a", productionLeaseConfig(), clock.now)
			lease.step()
			status := lease.Status()
			if !status.Holding {
				t.Fatalf("RIG: pod-a did not take the lease: %+v", status)
			}
			const left = 2 * time.Second
			clock.advance(leaseTTL - leaseMargin - left)
			termCtx, endTerm := context.WithCancel(context.Background())
			defer endTerm()
			var checked atomic.Int64
			old.deps.consumers.afterStoredRowRead = func() { checked.Store(time.Now().UnixNano()) }
			reached := make(chan struct{})
			var once sync.Once
			old.deps.consumers.consumers.SetCreateFault(func(string) error {
				once.Do(func() {
					defer close(reached)
					switch row.cut {
					case "deadline":
						clock.advance(left)
						time.Sleep(time.Until(time.Unix(0, checked.Load()).Add(left + 200*time.Millisecond)))
					case "term":
						endTerm()
						time.Sleep(200 * time.Millisecond)
					}
				})
				return nil
			})
			old.relays.setOwned(&relayTerm{ctx: termCtx, untilLoss: func() time.Duration { return lease.UntilLoss(status.Term) }})
			testwait.Receive(t, "RIG: the old pod's restart to write its record, delete the consumer and reach its create", reached)
			want := []contracts.Envelope{held}
			if row.cut == "" {
				requireFrames(t, standIn.receive(t, 1), held)
				awaitAcked(t, old.consumers, sessionID, heldSeq)
				want = nil
			} else {
				awaitLines(t, old, relayRestartCutOff, sessionID, 1)
				requireNoConsumer(t, old.consumers, sessionID)
			}
			old.relays.clearOwned(nil)
			endTerm()
			if !old.relays.runs.wait(testwait.Context(t)) {
				t.Fatal("RIG: the old pod's relay did not end with its term")
			}

			next := newRelayRigUnownedOn(t, relayRigClient(t, old.url), old.url, relayPauseFirst, relayPauseMax)
			waitFor(t, "RIG: the next holder to read the session's entry", func() bool {
				_, err := next.harness.sessions.Get(sessionID)
				return err == nil
			})
			tookOver := time.Now()
			next.relays.setOwned(endlessTerm())
			sent := map[string]time.Time{held.EventID: tookOver}
			for range 3 {
				item, _ := next.storeEvent(t, agent)
				want = append(want, item)
				sent[item.EventID] = time.Now()
			}
			var frames []relayedFrame
			for end := time.After(bound); len(frames) < len(want); {
				select {
				case frame := <-standIn.frames:
					frames = append(frames, frame)
					continue
				case <-end:
				}
				break
			}
			if len(frames) < len(want) {
				_, err := next.consumers.Info(testwait.Context(t), sessionID)
				t.Fatalf("PRODUCT: the session received %v, %d of the %d messages it is owed, within %s of the take-over and with no registration; its consumer reads %v", frameEvents(frames), len(frames), len(want), bound, err)
			}
			requireFrames(t, frames, want...)
			relayer := strings.TrimSuffix(next.relays.replyPrefix, ".")
			for _, frame := range frames {
				if late := frame.arrived.Sub(sent[frame.item.EventID]); late > bound {
					t.Errorf("PRODUCT: seq %d reached the session %s after the take-over or its sending, want within %s", frame.seq, late, bound)
				}
				if got := frame.listener(); got != relayer {
					t.Errorf("seq %d was relayed by %s, want the next holder %s", frame.seq, got, relayer)
				}
			}
			t.Logf("FACT: the next holder relayed the first message %s after the take-over", frames[0].arrived.Sub(tookOver))
			standIn.none(t, time.Second)
		})
	}
}

func TestARelayWhoseOwnRestartDeletedTheConsumerCountsTheSessionWhileItsCreateKeepsFailing(t *testing.T) {
	t.Parallel()
	met := metrics.New()
	rig, fake := newRelayRigOnFakeClock(t, func(relays *sessionRelays) {
		relays.delivery.consumerCounts = newSessionConsumerCounts(met)
	})
	sessionID, standIn, held, _ := sessionWithAHeldFrameOn(t, rig, "ses_own_delete_create_fails_")
	failed := failCreates(t, rig, sessionID, 3)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	awaitCreateFailure(t, failed)
	requireNoConsumer(t, rig.consumers, sessionID)
	at, retry := fake.Now().Add(relayRetryFirst), 2*relayRetryFirst
	fake.AwaitArmedAt(t, "the relay's retry after the create of the restart that deleted the consumer failed", at)
	requireCounts(t, met, outcomeCounts{consumerMissingMetric: 0, sessionsWithoutConsumerMetric: 0})
	for range 2 {
		fake.Set(at)
		awaitCreateFailure(t, failed)
		at = at.Add(retry)
		retry *= 2
		fake.AwaitArmedAt(t, "the relay's retry after its create at the pending start failed", at)
		requireCounts(t, met, outcomeCounts{consumerMissingMetric: 1, sessionsWithoutConsumerMetric: 1})
	}
	fake.Set(at)
	requireFrames(t, standIn.receive(t, 1), held)
	awaitCounts(t, met, outcomeCounts{consumerMissingMetric: 1, sessionsWithoutConsumerMetric: 0})
}
