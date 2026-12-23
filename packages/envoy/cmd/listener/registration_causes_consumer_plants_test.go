package main

import (
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The consumer missing at the relay: the server removes the session's consumer, as its inactive
// threshold does, and the relay pauses with no consumer.
func plantConsumerMissing(t *testing.T) {
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "missing", "notifications.team.causes")
	c.keep(t, s)
	paused := c.a.logCount(causeRelayPausedNoConsumer, s.id)
	if err := c.js(t).DeleteConsumer(bus.Stream, s.consumer); err != nil {
		t.Fatalf("remove the consumer of %s: %v", s.id, err)
	}
	awaitCauseLog(t, c.a, s, causeRelayPausedNoConsumer, paused)
	c.register(t, s, "the registration after the relay paused with no consumer", wantFullPath)
	awaitPulled(t, c.a.consumers, []string{s.id})
	c.register(t, s, "the heartbeat after that full registration", wantUnchangedPath)
}

// The lines A's relay writes when it hears a delete of its session's consumer: the pull that waited
// on the consumer ends, and the restart that follows pauses where the consumer is gone
// (sessionRelays.restartFailed).
const (
	causeRelayPullEnded = "session relay pull ended; restarting at the ack floor"
	causeRelayPaused    = "session relay paused: the session has no consumer; its next registration creates one"
)

// reapOnSecond plays rig B's session reaper on s: B deletes s's entry and then its consumer, and a
// registration of s on rig A lands between B's read of the deleted entry and B's delete of the
// consumer, so B's repair after the delete runs (deleteConsumer). arm sets the fault of B's repair
// once the delete is answered, and disarm clears it once the repair's fence has ended; either may
// be nil. It returns once the rewrites of the entry B's repair asked for have ended, since those
// are how B's delete and repair reach A, and once A's relay has heard the delete and ended the
// restart it makes for it. The registration in the race restarts A's relay, whose new pull waits
// on the consumer when B deletes it (holdBetweenPulls holds one request only), so A's relay hears
// the delete and pauses, or pulls again from the consumer B's repair made, at a moment nothing else
// orders: a pause that marked the session during the row's next full registration left that
// registration unkept, and a restart's consumer read could land in the next heartbeat's window.
func (c *causeCase) reapOnSecond(t *testing.T, b *causeRig, s *causeSession, arm, disarm func()) {
	t.Helper()
	ctx := testwait.Context(t)
	if err := b.harness.sessions.Delete(ctx, s.id); err != nil {
		t.Fatalf("delete the entry of %s on the second listener: %v", s.id, err)
	}
	testwait.Eventually(t, "A's copy to observe the entry's deletion before the racing registration", func() bool {
		_, state := c.a.harness.sessions.Lookup(s.id)
		return state == session.Gone
	})
	var heard, paused, beforeDelete int
	b.hooks.beforeConsumerDelete.set(func(sessionID string) {
		if sessionID == s.id {
			c.register(t, s, "the registration that lands between the second listener's read of the deleted entry and its delete of the consumer", wantFullPath)
			awaitPulled(t, c.a.consumers, []string{s.id})
			c.register(t, s, "the heartbeat kept before the second listener deletes the consumer", wantUnchangedPath)
			heard, paused = c.a.logCount(causeRelayPullEnded, s.id), c.a.logCount(causeRelayPaused, s.id)
			beforeDelete = c.wire.syncRig(t, c.a.sessionConsumerRig)
		}
	})
	b.hooks.beforeDeleteRepair.set(func(sessionID string) {
		if sessionID == s.id && arm != nil {
			arm()
		}
	})
	b.hooks.afterDeleteRepairFence.set(func(sessionID string) {
		if sessionID == s.id && disarm != nil {
			disarm()
		}
	})
	defer func() {
		b.hooks.beforeConsumerDelete.set(nil)
		b.hooks.beforeDeleteRepair.set(nil)
		b.hooks.afterDeleteRepairFence.set(nil)
	}()
	if !b.deps.consumers.deleteConsumer(ctx, b.deps, s.id, nil) {
		t.Fatalf("the second listener's delete of the consumer of %s did not reach its repair", s.id)
	}
	b.deps.consumers.rewrites.await(ctx)
	c.wire.syncConsumer(t, b.deps.consumers.consumers)
	testwait.Eventually(t, "A's relay to hear the second listener's delete of the consumer", func() bool {
		return c.a.logCount(causeRelayPullEnded, s.id) > heard
	})
	pull := causePullSubject(s.consumer)
	testwait.Eventually(t, "A's relay to end its restart after the delete: paused, or pulling from the consumer B's repair made", func() bool {
		if c.a.logCount(causeRelayPaused, s.id) > paused {
			return true
		}
		return slices.Contains(c.wire.log[beforeDelete:c.wire.syncRig(t, c.a.sessionConsumerRig)], pull)
	})
}

// The consumer missing, met outside the relay: a second listener's repair after its delete whose
// Ensure the server answers with an error, so the consumer stays deleted.
func plantConsumerMissingOffRelay(t *testing.T) {
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "missing-off-relay", "notifications.team.causes")
	c.keep(t, s)
	c.holdBetweenPulls(t, s)
	b := c.second(t, causeRigConfig{})
	consumers := b.deps.consumers.consumers
	var faulted atomic.Int32
	c.reapOnSecond(t, b, s, func() {
		consumers.SetInfoFault(func(consumer string) error {
			if consumer != s.consumer {
				return nil
			}
			faulted.Add(1)
			return &jetstream.APIError{Code: http.StatusInternalServerError, Description: "a consumer read the row planted the server to refuse"}
		})
	}, func() { consumers.SetInfoFault(nil) })
	if faulted.Load() == 0 {
		t.Fatalf("the plant did not take: the second listener's repair made no consumer call for %s", s.id)
	}
	c.fullThenUnchangedAfterRestart(t, s, "a second listener's repair whose Ensure the server refused")
}

// The consumer created again at a new start: the relay's restart at the ack floor, which the
// session's answer to the paused relay's probe of an unanswered frame after an answered one makes,
// creates the consumer again at the unanswered frame's sequence; and a second listener's
// registration of the session whose repair creates the consumer again after a delete raced it.
func plantConsumerRecreated(t *testing.T) {
	relayClock := clocktest.New(time.Now())
	c := newCauseCase(t, causeRigConfig{relayClock: relayClock})
	s := newCauseSession(t, "recreated", "notifications.team.causes")
	c.keep(t, s)
	ctx := testwait.Context(t)
	unanswered := c.recreateAtFloor(t, s, relayClock)
	awaitPulled(t, c.a.consumers, []string{s.id})
	answer := c.register(t, s, "the registration after the relay's restart created the consumer again at a new start", wantFullPath)
	if answer.Delivery == nil || answer.Delivery.ConsumerStart != unanswered {
		t.Errorf("the full registration after the restart answered %s, want consumer_start %d", answer.raw, unanswered)
	}
	c.register(t, s, "the heartbeat after that full registration", wantUnchangedPath)

	b := c.second(t, causeRigConfig{})
	js := c.js(t)
	var deleted atomic.Bool
	b.hooks.afterRepairPlan.set(func(string) {
		if deleted.CompareAndSwap(false, true) {
			if err := js.DeleteConsumer(bus.Stream, s.consumer); err != nil {
				t.Errorf("delete the consumer of %s under the second listener's repair: %v", s.id, err)
			}
		}
	})
	b.postOK(t, "/v1/interests/subscribe", s.encoded(t, s.body))
	b.hooks.afterRepairPlan.set(nil)
	c.wire.syncConsumer(t, b.deps.consumers.consumers)
	if !deleted.Load() {
		t.Fatalf("the plant did not take: the second listener's registration of %s made no repair", s.id)
	}
	if _, err := c.a.consumers.Info(ctx, s.id); err != nil {
		t.Fatalf("the plant did not take: the second listener's repair left %s no consumer: %v", s.id, err)
	}
	c.register(t, s, "the registration after a second listener's repair created the consumer again", wantFullPath)
	awaitPulled(t, c.a.consumers, []string{s.id})
	c.register(t, s, "the heartbeat after that full registration", wantUnchangedPath)
}

// recreateAtFloor has the relay of s on rig A, whose relay clock is relayClock, create its consumer
// again at a new start, as its restart at the ack floor does once the session answers the probe of
// an unanswered frame that follows an answered one: a stand-in of the session answers one frame and
// leaves the next unanswered, the relay pauses once that frame's receipt wait passes, and once its
// first backoff does it sends that frame again as its probe, on the consumer it has
// (sessionRelays.probeNATS). The stand-in answers the probe with its receipt alone, which takes the
// restart (relayRewindReply) and acknowledges nothing, so the restart finds the frame still awaiting
// its ack and creates the consumer at the frame's sequence. A done could reach the server first, and
// a restart that finds nothing awaiting an ack keeps the consumer
// (bus.SessionConsumers.RestartAtFloor). The stand-in then answers the frame the restart sends
// again, and the call returns once the consumer has acknowledged it, answering that sequence, the
// consumer's new start.
func (c *causeCase) recreateAtFloor(t *testing.T, s *causeSession, relayClock *clocktest.Fake) uint64 {
	t.Helper()
	ctx := testwait.Context(t)
	var answering atomic.Bool
	answering.Store(true)
	standIn := startSessionStandIn(t, c.url, s.id, func(frame relayedFrame) []string {
		if answering.Load() {
			return answerDone(frame)
		}
		return nil
	})
	acked := func(seq uint64) {
		t.Helper()
		testwait.Until(t, fmt.Sprintf("the consumer of %s to ack through %d", s.id, seq), func() (string, bool) {
			info, err := c.a.consumers.Info(ctx, s.id)
			if err != nil {
				return err.Error(), false
			}
			return fmt.Sprintf("ack floor %d", info.AckFloor.Stream), info.AckFloor.Stream >= seq
		})
	}
	agent := contracts.LegacyAgentSubject(s.id)
	_, first := c.a.storeEvent(t, agent)
	acked(first)
	standIn.receive(t, 1)
	answering.Store(false)
	missed, unanswered := c.a.storeEvent(t, agent)
	standIn.receive(t, 1)
	relayClock.AwaitArmedAt(t, "the unanswered frame's receipt deadline", relayClock.Now().Add(relayReceiptWait))
	relayClock.Advance(relayReceiptWait)
	relayClock.AwaitArmedAt(t, "the paused relay's probe deadline", relayClock.Now().Add(relayPauseFirst))
	relayClock.Advance(relayPauseFirst)
	probe := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{probe}, missed)
	answering.Store(true)
	standIn.reply(probe, relayReplyReceived)
	testwait.Until(t, fmt.Sprintf("the session's answer to the probe to create the consumer of %s again at %d", s.id, unanswered), func() (string, bool) {
		info, err := c.a.consumers.Info(ctx, s.id)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("start %d", info.Config.OptStartSeq), info.Config.OptStartSeq == unanswered
	})
	requireFrames(t, standIn.receive(t, 1), missed)
	acked(unanswered)
	return unanswered
}

// The consumer deleted and created again by another listener: a second listener's session reaper
// deletes the consumer, and its repair creates it again for the registration that landed between.
func plantConsumerDeletedAndCreated(t *testing.T) {
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "deleted-created", "notifications.team.causes")
	c.keep(t, s)
	standIn := startSessionStandIn(t, c.url, s.id, answerDone)
	before, err := c.a.consumers.Info(testwait.Context(t), s.id)
	if err != nil {
		t.Fatal(err)
	}
	_, acknowledged := c.a.storeEvent(t, contracts.LegacyAgentSubject(s.id))
	standIn.receive(t, 1)
	testwait.Eventually(t, "the consumer's ack floor to advance before B deletes it", func() bool {
		info, err := c.a.consumers.Info(testwait.Context(t), s.id)
		return err == nil && info.AckFloor.Stream >= acknowledged
	})
	c.holdBetweenPulls(t, s)
	b := c.second(t, causeRigConfig{})
	c.reapOnSecond(t, b, s, nil, nil)
	ctx := testwait.Context(t)
	info, err := c.a.consumers.Info(ctx, s.id)
	if err != nil {
		t.Fatalf("the plant did not take: the second listener's repair left %s no consumer: %v", s.id, err)
	}
	if info.Config.OptStartSeq <= before.Config.OptStartSeq {
		t.Fatalf("B recreated the consumer at %d, want a new start past %d", info.Config.OptStartSeq, before.Config.OptStartSeq)
	}
	answer := c.register(t, s, "the registration after a second listener deleted the consumer and created it again", wantFullPath)
	if answer.Delivery == nil || answer.Delivery.ConsumerStart != info.Config.OptStartSeq {
		t.Errorf("the full registration after the repair answered %s, want the consumer's start %d", answer.raw, info.Config.OptStartSeq)
	}
	entry, err := c.a.harness.sessions.Get(s.id)
	if err != nil || entry.ConsumerStart != info.Config.OptStartSeq {
		t.Errorf("the full registration stored consumer_start %d, %v; want %d", entry.ConsumerStart, err, info.Config.OptStartSeq)
	}
	// A's relay ended its restart after the delete in one of two ways (reapOnSecond): it found the
	// consumer B's repair made and pulls from it, and this registration restarts nothing; or it
	// paused, and this registration, which names that consumer, restarts it onto it. The heartbeat
	// waits for a pull on that consumer, which in the second way follows the restart's consumer
	// read, so that read is not the heartbeat's; the first way leaves no new pull to wait for.
	awaitPulled(t, c.a.consumers, []string{s.id})
	c.register(t, s, "the heartbeat after that full registration", wantUnchangedPath)
}

// A repair after a delete whose Ensure did not answer: a second listener's repair whose consumer
// create fails unsent, as one whose answer was lost, so it may have created the consumer; here it
// created none.
func plantDeleteRepairUnanswered(t *testing.T) {
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "repair-unanswered", "notifications.team.causes")
	c.keep(t, s)
	c.holdBetweenPulls(t, s)
	b := c.second(t, causeRigConfig{})
	consumers := b.deps.consumers.consumers
	var faulted atomic.Int32
	c.reapOnSecond(t, b, s, func() {
		consumers.SetCreateFault(func(consumer string) error {
			if consumer != s.consumer {
				return nil
			}
			faulted.Add(1)
			return natsgo.ErrTimeout
		})
	}, func() { consumers.SetCreateFault(nil) })
	if faulted.Load() == 0 {
		t.Fatalf("the plant did not take: the second listener's repair sent no consumer create for %s", s.id)
	}
	c.fullThenUnchangedAfterRestart(t, s, "a second listener's repair whose consumer create did not answer")
}
