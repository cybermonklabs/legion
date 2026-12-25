package main

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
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
	paused := c.a.logCount(causeRelayPausedNoConsumer, s.id)
	if err := c.js(t).DeleteConsumer(bus.Stream, s.consumer); err != nil {
		t.Fatalf("remove the consumer of %s: %v", s.id, err)
	}
	awaitCauseLog(t, c.a, s, causeRelayPausedNoConsumer, paused)
	c.register(t, s, "the registration after the relay paused with no consumer", wantFullPath)
	awaitPulled(t, c.a.consumers, []string{s.id})
	c.register(t, s, "the heartbeat after that full registration", wantUnchangedPath)
}

const (
	causeRelayPullEnded = "session relay pull ended; restarting at the ack floor"
	causeRelayPaused    = "session relay paused: the session has no consumer; its next registration creates one"
)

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

func plantDeleteRepairReadFailed(t *testing.T) {
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "repair-read", "notifications.team.causes")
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

func TestOrdinaryUnsubscribeRechecksInterestAfterCompareAndSwapConflict(t *testing.T) {
	const kept = "notifications.team.ordinary-interest-raced"
	const added = "notifications.team.ordinary-interest-new"
	const role = "ordinary-interest-raced-role"
	for _, tc := range []struct {
		name    string
		broker  bool
		hasRole bool
		status  int
	}{
		{"topic removal and loose registration", false, false, http.StatusOK},
		{"topic removal and broker registration", true, false, http.StatusForbidden},
		{"role release and loose registration", false, true, http.StatusOK},
		{"role release and broker registration", true, true, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newCauseSession(t, "ordinary_race", kept)
			paused := &ordinaryInterestWritePause{key: s.id}
			c := newCauseCase(t, causeRigConfig{storeOptions: []store.OpenOption{store.WithBucketWrap(paused.wrap)}})
			b := c.second(t, causeRigConfig{})
			c.a.postOK(t, subscribeRoute, s.encoded(t, s.body))
			freezeRegistrationBudgets(c.a.deps, b.deps)
			ctx := testwait.Context(t)
			topics := []string{kept}
			if tc.hasRole {
				row, claim, err := c.a.deps.registry.SetRoleWithPrevious(ctx, store.RoleClaimRequest{
					SessionID: s.id, Role: role, ClientInstanceID: "first-process",
				})
				if err != nil || claim.HolderSessionID != s.id || !slices.Contains(row.Topics, contracts.RoleTopicPrefix+role) {
					t.Fatalf("seed the loose role release: %+v, %+v (%v)", row, claim, err)
				}
				topics = append(topics, contracts.RoleTopicPrefix+role)
			}
			payload := s.encoded(t, causeBody{"session_id": s.id, "topics": topics, "client_instance_id": "first-process"})
			_, initial, err := c.a.deps.registry.FromLeader(ctx, s.id)
			if err != nil || initial == 0 {
				t.Fatalf("initial revision = %d, %v", initial, err)
			}
			entered, proceed := make(chan uint64, 1), make(chan struct{})
			unpause := sync.OnceFunc(func() { close(proceed) })
			defer unpause()
			pause := func(revision uint64) {
				entered <- revision
				<-proceed
			}
			paused.once.Store(&pause)
			answered := make(chan int, 1)
			go func() {
				answered <- c.a.send(http.MethodPost, "/v1/interests/unsubscribe", payload, nil).Code
			}()
			select {
			case revision := <-entered:
				if revision != initial {
					t.Fatalf("removal write compared revision %d, want %d", revision, initial)
				}
			case status := <-answered:
				t.Fatalf("removal answered %d before reaching its first interest write", status)
			case <-ctx.Done():
				t.Fatalf("waiting for the first interest write: %v", ctx.Err())
			}
			if tc.hasRole {
				claim, err := c.a.deps.registry.RoleClaimFromLeader(ctx, role)
				if err != nil || claim.HolderSessionID != s.id || claim.HandedBack {
					t.Fatalf("ordinary request released the role before writing the interest fence: %+v (%v)", claim, err)
				}
			}
			var caller *ciphertoken.Caller
			if tc.broker {
				caller = &ciphertoken.Caller{Session: s.id, Person: "person@example.com", Projects: []string{"PRIV"}, ProjectScope: ciphertoken.ProjectScopeNamed}
			}
			registration := s.encoded(t, s.body.with("topics", []string{kept, added}).with("delivery.epoch", "epoch-2"))
			requireStatus(t, b.send(http.MethodPost, subscribeRoute, registration, caller), http.StatusOK, "registration on the second listener")
			before, advanced, err := b.deps.registry.FromLeader(ctx, s.id)
			generation, ready := before.ReachScope()
			if err != nil || advanced <= initial || ready != tc.broker || (generation != "") != tc.broker || !slices.Contains(before.Topics, added) {
				t.Fatalf("racing registration left interest %+v at %d, scope %q ready %t (%v)", before, advanced, generation, ready, err)
			}
			unpause()
			if status := testwait.Receive(t, "ordinary removal to answer after the conflict", answered); status != tc.status {
				t.Fatalf("removal answered %d, want %d", status, tc.status)
			}
			after, revision, err := b.deps.registry.FromLeader(ctx, s.id)
			if err != nil || !slices.Contains(after.Topics, added) || slices.Contains(after.Topics, kept) != tc.broker || (revision == advanced) != tc.broker {
				t.Fatalf("interest after removal = %+v at %d (%v), racing registration had revision %d", after, revision, err, advanced)
			}
			if tc.hasRole {
				claim, err := b.deps.registry.RoleClaimFromLeader(ctx, role)
				if err != nil || (claim.HolderSessionID == s.id) != tc.broker || claim.HandedBack {
					t.Fatalf("role after raced removal = %+v (%v), want held = %t", claim, err, tc.broker)
				}
			}
			info, err := b.harness.client.JS().ConsumerInfo(bus.Stream, s.consumer)
			if err != nil {
				t.Fatal(err)
			}
			if filters := info.Config.FilterSubjects; !slices.Contains(filters, added) || slices.Contains(filters, kept) != tc.broker {
				t.Fatalf("filters after raced removal = %v", filters)
			}
		})
	}
}

type ordinaryInterestWritePause struct {
	key  string
	once atomic.Pointer[func(uint64)]
}

func (p *ordinaryInterestWritePause) wrap(kv bus.KeyValue) bus.KeyValue {
	return bus.NewKeyValue(kv.Legacy(), ordinaryInterestWritePauseJS{KeyValue: kv.WatchHandle(), pause: p}, kv.Streams())
}

type ordinaryInterestWritePauseJS struct {
	jetstream.KeyValue
	pause *ordinaryInterestWritePause
}

func (j ordinaryInterestWritePauseJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	if key == j.pause.key {
		if pause := j.pause.once.Swap(nil); pause != nil {
			(*pause)(revision)
		}
	}
	return j.KeyValue.Update(ctx, key, value, revision)
}
