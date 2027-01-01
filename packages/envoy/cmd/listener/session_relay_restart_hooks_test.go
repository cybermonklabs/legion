//go:build testhooks

package main

import (
	"context"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
