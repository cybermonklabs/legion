//go:build testhooks

package main

import (
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

func plantFilterUnconfirmed(t *testing.T) {
	const second = "notifications.team.causes-second"
	interests := &causeReadFault{}
	c := newCauseCase(t, causeRigConfig{storeOptions: []store.OpenOption{store.WithBucketWrap(interests.wrap)}})
	s := newCauseSession(t, "filter", "notifications.team.causes", second)
	c.keep(t, s)

	var plant atomic.Bool
	c.a.hooks.afterStoredRowRead.set(func(string) {
		if plant.CompareAndSwap(true, false) {
			interests.arm(s.id, errCausePlantedRead)
		}
	})
	unjudged := c.a.logCount(causeFilterUnjudged, s.id)
	plant.Store(true)
	s.body = s.body.with("delivery.epoch", "epoch-2")
	c.register(t, s, "a registration of a new epoch, which restarts the relay", wantFullPath)
	restarted := c.lastFrom
	awaitCauseLog(t, c.a, s, causeFilterUnjudged, unjudged)
	c.a.hooks.afterStoredRowRead.set(nil)
	c.wire.awaitPull(t, s.consumer, restarted)
	c.fullThenUnchanged(t, s, "the relay settle's filter write left unjudged on this listener")

	secondInterests := &causeReadFault{}
	b := c.second(t, causeRigConfig{storeOptions: []store.OpenOption{store.WithBucketWrap(secondInterests.wrap)}})
	var armed atomic.Bool
	b.hooks.afterFilterUpdate.set(func(string) {
		if armed.CompareAndSwap(false, true) {
			secondInterests.arm(s.id, errCausePlantedRead)
		}
	})
	unjudged = b.logCount(causeFilterUnjudged, s.id)
	if err := c.a.consumers.UpdateFilter(testwait.Context(t), s.id, []string{contracts.LegacyAgentSubject(s.id)}); err != nil {
		t.Fatalf("set the consumer's filter before B's refollow: %v", err)
	}
	if err := b.deps.consumers.refollow(testwait.Context(t), b.deps, s.id); err != nil {
		t.Fatalf("refollow the stored row on the second listener: %v", err)
	}
	b.hooks.afterFilterUpdate.set(nil)
	requireCauseLogged(t, b, s, causeFilterUnjudged, unjudged)
	b.deps.consumers.rewrites.await(testwait.Context(t))
	c.wire.syncConsumer(t, b.deps.consumers.consumers)
	c.fullThenUnchanged(t, s, "an unsubscribe's filter write left unjudged on a second listener")
}

func plantConsumerMissing(t *testing.T) {
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "missing", "notifications.team.causes")
	c.keep(t, s)
	missed := c.a.logCount(relayFoundNoConsumer, s.id)
	if err := c.js(t).DeleteConsumer(bus.Stream, s.consumer); err != nil {
		t.Fatalf("remove the consumer of %s: %v", s.id, err)
	}
	awaitCauseLog(t, c.a, s, relayFoundNoConsumer, missed)
	c.register(t, s, "the registration after the relay found no consumer", wantFullPath)
	awaitPulled(t, c.a.consumers, []string{s.id})
	c.register(t, s, "the heartbeat after that full registration", wantUnchangedPath)
}

const causeRelayPullEnded = "session relay pull ended; restarting at the ack floor"

func (c *heldPullCase) reapOnSecond(t *testing.T, b *causeRig, s *causeSession, arm, disarm func()) {
	t.Helper()
	ctx := testwait.Context(t)
	dropped := make(chan struct{}, 1)
	c.a.hooks.afterRunDropped.set(func(sessionID string) {
		if sessionID == s.id {
			select {
			case dropped <- struct{}{}:
			default:
			}
		}
	})
	if err := b.harness.sessions.Delete(ctx, s.id); err != nil {
		t.Fatalf("delete the entry of %s on the second listener: %v", s.id, err)
	}
	testwait.Eventually(t, "A's copy to observe the entry's deletion before the racing registration", func() bool {
		_, state := c.a.harness.sessions.Lookup(s.id)
		return state == session.Gone
	})
	awaitRegistrationMemory(t, c.a, 0, "the session's entry was deleted")
	testwait.Receive(t, "A's relay loop to drop the run of the deleted entry", dropped)
	c.a.hooks.afterRunDropped.set(nil)
	var heard, missed, beforeDelete int
	b.hooks.beforeConsumerDelete.set(func(sessionID string) {
		if sessionID == s.id {
			sent := c.pulls.Sent()
			c.register(t, s, "the registration that lands between the second listener's read of the deleted entry and its delete of the consumer", wantFullPath)
			if c.heldPull != nil {
				c.heldPull()
			}
			testwait.Eventually(t, "the relay run that registration starts to send its pull request", func() bool { return c.pulls.Sent() > sent })
			awaitPulled(t, c.a.consumers, []string{s.id})
			c.register(t, s, "the next heartbeat, which finds the consumer there again", wantFullPath)
			c.register(t, s, "the heartbeat kept before the second listener deletes the consumer", wantUnchangedPath)
			heard, missed = c.a.logCount(causeRelayPullEnded, s.id), c.a.logCount(relayFoundNoConsumer, s.id)
			beforeDelete = c.wire.syncRig(t, c.a.sessionConsumerRig)
			c.holdRelayLoop(t)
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
	testwait.Eventually(t, "A's relay to end its restart after the delete: with no consumer found, or pulling from the consumer B's repair made", func() bool {
		if c.a.logCount(relayFoundNoConsumer, s.id) > missed {
			return true
		}
		return slices.Contains(c.wire.log[beforeDelete:c.wire.syncRig(t, c.a.sessionConsumerRig)], pull)
	})
}

func plantConsumerMissingOffRelay(t *testing.T) {
	s := newCauseSession(t, "missing-off-relay", "notifications.team.causes")
	c := newHeldPullCase(t, s)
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
	leavePullWaiting(t, c.a.harness.client.Conn, s.id)
	standIn.reply(probe, bus.RelayReplyReceived)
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

func plantConsumerDeletedAndCreated(t *testing.T) {
	s := newCauseSession(t, "deleted-created", "notifications.team.causes")
	c := newHeldPullCase(t, s)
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
	c.resumeRelayLoop()
	if answer.Delivery == nil || answer.Delivery.ConsumerStart != info.Config.OptStartSeq {
		t.Errorf("the full registration after the repair answered %s, want the consumer's start %d", answer.raw, info.Config.OptStartSeq)
	}
	entry, err := c.a.harness.sessions.Get(s.id)
	if err != nil || entry.ConsumerStart != info.Config.OptStartSeq {
		t.Errorf("the full registration stored consumer_start %d, %v; want %d", entry.ConsumerStart, err, info.Config.OptStartSeq)
	}
	awaitPulled(t, c.a.consumers, []string{s.id})
	c.register(t, s, "the heartbeat after that full registration", wantUnchangedPath)
}

func plantConsumerUnconfirmed(t *testing.T) {
	sessions := &causeReadFault{}
	c := newCauseCase(t, causeRigConfig{sessionOptions: []session.SessionRegistryOption{session.WithSessionBucketWrap(sessions.wrap)}})
	s := newCauseSession(t, "unconfirmed", "notifications.team.causes")
	c.keep(t, s)

	var plant atomic.Bool
	c.a.hooks.beforeRepairPlan.set(func(string) {
		if plant.CompareAndSwap(true, false) {
			sessions.arm(s.id, errCausePlantedRead)
		}
	})
	failed := c.a.logCount(causeRepairReadFailed, s.id)
	plant.Store(true)
	s.body = s.body.with("title", "a session whose repair could not read its record")
	c.register(t, s, "a registration whose repair could not read the session's record", wantFullPath)
	c.a.hooks.beforeRepairPlan.set(nil)
	if sessions.takenCount() == 0 {
		t.Fatalf("the plant did not take: the registration's repair read no record of %s", s.id)
	}
	requireCauseLogged(t, c.a, s, causeRepairReadFailed, failed)
	c.fullThenUnchanged(t, s, "a registration whose consumer its repair left unconfirmed")

	secondSessions := &causeReadFault{}
	b := c.second(t, causeRigConfig{sessionOptions: []session.SessionRegistryOption{session.WithSessionBucketWrap(secondSessions.wrap)}})
	var armed atomic.Bool
	b.hooks.beforeRepairPlan.set(func(string) {
		if armed.CompareAndSwap(false, true) {
			secondSessions.arm(s.id, errCausePlantedRead)
		}
	})
	failed = b.logCount(causeRepairReadFailed, s.id)
	b.postOK(t, "/v1/interests/subscribe", s.encoded(t, s.body))
	b.hooks.beforeRepairPlan.set(nil)
	requireCauseLogged(t, b, s, causeRepairReadFailed, failed)
	c.wire.syncConsumer(t, b.deps.consumers.consumers)
	c.fullThenUnchanged(t, s, "a second listener's registration whose consumer its repair left unconfirmed")
}

func plantDeleteRepairUnanswered(t *testing.T) {
	s := newCauseSession(t, "repair-unanswered", "notifications.team.causes")
	c := newHeldPullCase(t, s)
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

func plantDeleteRepairReadFailed(t *testing.T) {
	s := newCauseSession(t, "repair-read", "notifications.team.causes")
	c := newHeldPullCase(t, s)
	c.keep(t, s)
	c.holdBetweenPulls(t, s)
	sessions := &causeReadFault{}
	b := c.second(t, causeRigConfig{sessionOptions: []session.SessionRegistryOption{session.WithSessionBucketWrap(sessions.wrap)}})
	for _, plant := range []struct {
		err   error
		cause string
	}{
		{errCausePlantedRead, "a second listener's repair whose read of the session's record failed"},
		{natsgo.ErrKeyNotFound, "a second listener's repair whose read found no record of the session"},
	} {
		taken := sessions.takenCount()
		c.reapOnSecond(t, b, s, func() { sessions.arm(s.id, plant.err) }, func() { sessions.arm("", nil) })
		if sessions.takenCount() == taken {
			t.Fatalf("the plant did not take: the second listener's repair read no record of %s", s.id)
		}
		c.fullThenUnchangedAfterRestart(t, s, plant.cause)
	}
}
