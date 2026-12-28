package main

import (
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
)

type behindRig struct {
	*relayRig
	fake *clocktest.Fake
}

func newBehindRig(t *testing.T, leased bool) behindRig {
	t.Helper()
	rig, fake := newRelayRigUnownedOnFakeClock(t)
	rig.relays.cfg.leased = leased
	return behindRig{relayRig: rig, fake: fake}
}

// idle registers a session with nothing unconfirmed and leaves another relay's pull request on its
// consumer, as a pod does that is lost with its node.
func (r behindRig) idle(t *testing.T) (sessionID string, standIn *sessionStandIn, lost *bus.SessionPull) {
	t.Helper()
	sessionID = "ses_relay_behind_" + id.New()
	standIn = startSessionStandIn(t, r.url, sessionID, nil)
	r.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	lost = r.pullAsLostPod(t, sessionID)
	r.waiting(t, sessionID, 1)
	return sessionID, standIn, lost
}

func (r behindRig) pullAsLostPod(t *testing.T, sessionID string) *bus.SessionPull {
	t.Helper()
	name, _ := bus.SessionConsumerName(sessionID)
	lost, err := r.consumers.Pull(testwait.Context(t), sessionID, name)
	if err != nil {
		t.Fatalf("pull %s as the lost pod: %v", sessionID, err)
	}
	t.Cleanup(lost.Stop)
	return lost
}

func (r behindRig) waiting(t *testing.T, sessionID string, requests int) *jetstream.ConsumerInfo {
	t.Helper()
	return testwait.Until(t, "the consumer of "+sessionID+" to show its pull requests", func() (*jetstream.ConsumerInfo, bool) {
		info, err := r.consumers.Info(testwait.Context(t), sessionID)
		if err != nil {
			t.Fatalf("read the consumer of %s: %v", sessionID, err)
		}
		return info, info.NumWaiting == requests
	})
}

// awaitWaiting returns once runs relays each wait for their next look.
func (r behindRig) awaitWaiting(t *testing.T, runs int) {
	t.Helper()
	r.fake.AwaitArmedCountAt(t, "the waiting relays' next looks", r.fake.Now().Add(relayLookEvery), runs)
}

func (r behindRig) take(t *testing.T, lost *bus.SessionPull, sessionID string) contracts.Envelope {
	t.Helper()
	item, seq := r.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	msg, err := lost.Next(testwait.Context(t))
	if err != nil || msg.StreamSeq != seq {
		t.Fatalf("the lost pod's request was handed %d, %v; want %d", msg.StreamSeq, err, seq)
	}
	return item
}

// A term is gained while the requests of a lost pod wait on two idle sessions' consumers, and a
// third session has an undelivered message. The third is sent its message before the first look, so
// it does not wait behind the idle ones. Of those, the one whose request took a message gets it
// again, before the next message, from a consumer made again. The one whose request ended keeps
// its consumer.
func TestAGainWaitsOnlyForTheIdleSessionsThatALostPodsRequestWaitsOn(t *testing.T) {
	t.Parallel()
	rig := newBehindRig(t, true)
	taken, takenStandIn, takes := rig.idle(t)
	kept, keptStandIn, ends := rig.idle(t)
	busy := "ses_relay_behind_busy_" + id.New()
	busyStandIn := startSessionStandIn(t, rig.url, busy, nil)
	rig.subscribe(t, consumerRegistration(busy, "epoch-1"))
	undelivered, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(busy))

	rig.relays.setOwned(true)
	requireFrames(t, busyStandIn.receive(t, 1), undelivered)
	rig.awaitWaiting(t, 2)
	first := rig.take(t, takes, taken)
	second := rig.take(t, takes, taken)
	ends.Stop()
	before := rig.waiting(t, kept, 0)

	rig.fake.Advance(relayLookEvery)
	requireFrames(t, takenStandIn.receive(t, 2), first, second)
	after := rig.waiting(t, kept, 1)
	if !after.Created.Equal(before.Created) {
		t.Fatalf("the consumer of the session whose request ended was made again at %s, want the one of %s kept", after.Created, before.Created)
	}
	third, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(kept))
	requireFrames(t, keptStandIn.receive(t, 1), third)
}

func TestAWaitingRelayFollowsItsTermAndItsNewestRegistration(t *testing.T) {
	t.Parallel()
	rig := newBehindRig(t, true)
	sessionID, standIn, lost := rig.idle(t)
	rig.relays.setOwned(true)
	rig.awaitWaiting(t, 1)

	rig.relays.setOwned(false)
	rig.fake.AwaitArmedWhere(t, "the ended term's relay to wait no more", func(armed []time.Time) bool { return !slices.Contains(armed, rig.fake.Now().Add(relayLookEvery)) })
	rig.relays.setOwned(true)
	rig.awaitWaiting(t, 1)
	const added = "notifications.team.added"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2", added))
	rig.fake.Advance(relayLookEvery)
	rig.awaitWaiting(t, 1)
	rig.waiting(t, sessionID, 1)

	lost.Stop()
	rig.waiting(t, sessionID, 0)
	rig.fake.Advance(relayLookEvery)
	rig.waiting(t, sessionID, 1)
	item, _ := rig.storeEvent(t, added)
	requireFrames(t, standIn.receive(t, 1), item)
}

// A request that still waits after relayWaitBound is renewed by a live relay, so the session's
// consumer is made again without it.
func TestARelayWaitsOnlyAsLongAsALostRequestCanLast(t *testing.T) {
	t.Parallel()
	rig := newBehindRig(t, true)
	sessionID, standIn, _ := rig.idle(t)
	before := rig.waiting(t, sessionID, 1)
	rig.relays.setOwned(true)
	for waited := time.Duration(0); waited < relayWaitBound; waited += relayLookEvery {
		rig.awaitWaiting(t, 1)
		rig.fake.Advance(relayLookEvery)
	}
	rig.awaitMadeAgain(t, sessionID, before)
	item, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	requireFrames(t, standIn.receive(t, 1), item)
}

func (r behindRig) awaitMadeAgain(t *testing.T, sessionID string, before *jetstream.ConsumerInfo) {
	t.Helper()
	testwait.Until(t, "the consumer of "+sessionID+" to be made again", func() (string, bool) {
		info, err := r.consumers.Info(testwait.Context(t), sessionID)
		if err != nil {
			return err.Error(), false
		}
		return info.Created.String(), info.Created.After(before.Created)
	})
}

// A list that shows no consumer says nothing of a request, so the relay reads its own consumer and
// does not wait out relayWaitBound.
func TestAWaitingRelayReadsItsOwnConsumerWhenTheListFails(t *testing.T) {
	t.Parallel()
	rig := newBehindRig(t, true)
	rig.relays.beforeAnswer = func(look *relayLook) { look.listed = nil }
	sessionID, standIn, lost := rig.idle(t)
	rig.relays.setOwned(true)
	rig.awaitWaiting(t, 1)
	rig.fake.Advance(relayLookEvery)
	rig.awaitWaiting(t, 1)
	rig.waiting(t, sessionID, 1)

	first := rig.take(t, lost, sessionID)
	rig.fake.Advance(relayLookEvery)
	requireFrames(t, standIn.receive(t, 1), first)
}

// The stored topics of a session name one more than its consumer's filter, as after a registration
// that was cut between the two. The filter is written before the relay waits: until then, the lost
// pod's request moves the consumer past the messages of the missing topic.
func TestARelayWritesTheStoredFilterBeforeItWaits(t *testing.T) {
	t.Parallel()
	rig := newBehindRig(t, true)
	const missing = "notifications.team.missing"
	sessionID := "ses_relay_behind_" + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", missing))
	if err := rig.consumers.UpdateFilter(testwait.Context(t), sessionID, []string{contracts.LegacyAgentSubject(sessionID)}); err != nil {
		t.Fatalf("take %s out of the consumer's filter: %v", missing, err)
	}
	lost := rig.pullAsLostPod(t, sessionID)
	before := rig.waiting(t, sessionID, 1)
	if slices.Contains(before.Config.FilterSubjects, missing) {
		t.Fatalf("the consumer filters on %v, want it without %s", before.Config.FilterSubjects, missing)
	}

	rig.relays.setOwned(true)
	rig.awaitWaiting(t, 1)
	after := rig.waiting(t, sessionID, 1)
	if !slices.Contains(after.Config.FilterSubjects, missing) || !after.Created.Equal(before.Created) {
		t.Fatalf("while the relay waits, the consumer made at %s filters on %v, want the one of %s with %s", after.Created, after.Config.FilterSubjects, before.Created, missing)
	}
	item, seq := rig.storeEvent(t, missing)
	if msg, err := lost.Next(testwait.Context(t)); err != nil || msg.StreamSeq != seq {
		t.Fatalf("the lost pod's request was handed %d, %v; want %d", msg.StreamSeq, err, seq)
	}
	rig.fake.Advance(relayLookEvery)
	requireFrames(t, standIn.receive(t, 1), item)
}

// A list that began before a relay started to wait can show its consumer without the request. The
// relay gets the next list.
func TestAWaitingRelayTakesNoListThatBeganBeforeItsWait(t *testing.T) {
	t.Parallel()
	rig := newBehindRig(t, true)
	began, answer := make(chan *relayLook), make(chan struct{})
	var once sync.Once
	rig.relays.beforeAnswer = func(look *relayLook) {
		once.Do(func() {
			began <- look
			<-answer
		})
	}
	rig.idle(t)
	late := "ses_relay_behind_late_" + id.New()
	rig.subscribe(t, consumerRegistration(late, "epoch-1"))
	free := rig.waiting(t, late, 0)
	rig.relays.setOwned(true)
	rig.waiting(t, late, 1)
	rig.awaitWaiting(t, 1)
	rig.fake.Advance(relayLookEvery)
	early := testwait.Receive(t, "the first relay's list", began)
	early.listed[late] = free

	rig.pullAsLostPod(t, late)
	rig.waiting(t, late, 2)
	rig.subscribe(t, consumerRegistration(late, "epoch-2"))
	rig.waiting(t, late, 1)
	rig.awaitWaiting(t, 1)
	rig.fake.Advance(relayLookEvery)
	testwait.Until(t, "the late relay to ask for a list of its own", func() (*relayLook, bool) {
		rig.relays.lookMu.Lock()
		defer rig.relays.lookMu.Unlock()
		next := rig.relays.nextLook
		return next, next != nil && next != early
	})
	close(answer)
	rig.awaitWaiting(t, 2)
	rig.waiting(t, late, 1)
}

func TestAListenerWithoutTheLeasePullsBesideAnotherRelaysRequest(t *testing.T) {
	t.Parallel()
	rig := newBehindRig(t, false)
	sessionID, _, _ := rig.idle(t)
	before := rig.waiting(t, sessionID, 1)
	rig.relays.setOwned(true)
	if after := rig.waiting(t, sessionID, 2); !after.Created.Equal(before.Created) {
		t.Fatalf("the consumer was made again at %s, want the one of %s kept beside the other relay's request", after.Created, before.Created)
	}
}
