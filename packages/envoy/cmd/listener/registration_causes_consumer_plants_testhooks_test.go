//go:build testhooks

package main

import (
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A filter write whose fence ends unconfirmed: the relay's settle after the restart a new epoch
// makes on the answering listener, whose read of the row after its write fails (left unjudged),
// and an unsubscribe's refollow on a second listener whose fence read fails the same way.
func plantFilterUnconfirmed(t *testing.T) {
	const second = "notifications.team.causes-second"
	interests := &causeReadFault{}
	c := newCauseCase(t, causeRigConfig{storeOptions: []store.OpenOption{store.WithBucketWrap(interests.wrap)}})
	s := newCauseSession(t, "filter", "notifications.team.causes", second)
	c.keep(t, s)

	var plant atomic.Bool
	c.a.hooks.afterStoredRowRead.set(func(string) {
		// The relay restart's own read of the row is this one; the fence's read after its write
		// is the next read of the key.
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
	// B's unjudged write reaches A through B's rewrite of the entry, made off this goroutine.
	b.deps.consumers.rewrites.await(testwait.Context(t))
	c.wire.syncConsumer(t, b.deps.consumers.consumers)
	c.fullThenUnchanged(t, s, "an unsubscribe's filter write left unjudged on a second listener")
}

// The consumer unconfirmed by the registration's own repair: a full registration whose repair's
// read of the session's record fails, on the answering listener, and the same registration on a
// second listener, whose entry write moves the revision the answering listener keeps.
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

// A repair after a delete whose read of its target fails, and one whose read finds no record, as a
// replica that lags answers while the leader holds the record, on a second listener.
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
