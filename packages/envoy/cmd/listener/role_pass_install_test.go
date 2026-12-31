//go:build testhooks

package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestAStopWaitsForAHandOverSubscriptionWhoseInstallationHasNotReturned(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                      string
		replaced, bindsBeforeWait bool
	}{
		{name: "the old subscription was still valid"},
		{name: "the old subscription was already replaced", replaced: true},
		{name: "the replacement binds before the shutdown wait", bindsBeforeWait: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			gate, latch := newPassHookGate(), newPassCallbackLatch()
			rig := newPassLifetimeRig(t, latch, gate.hold)
			t.Cleanup(gate.open)
			t.Cleanup(latch.open)
			before, releaseBefore := make(chan struct{}, 1), make(chan struct{})
			after, releaseAfter := make(chan *natsgo.Subscription, 1), make(chan struct{})
			resumeBefore := sync.OnceFunc(func() { close(releaseBefore) })
			resumeAfter := sync.OnceFunc(func() { close(releaseAfter) })
			t.Cleanup(resumeBefore)
			t.Cleanup(resumeAfter)
			t.Cleanup(rig.deps.client.BeforeCoreSubscriptionForTest(func() {
				before <- struct{}{}
				<-releaseBefore
			}))
			t.Cleanup(rig.deps.client.AfterCoreSubscriptionForTest(func(sub *natsgo.Subscription) {
				after <- sub
				<-releaseAfter
			}))
			const admitted = "admitted before the reconnect"
			kept, release := rig.holdAnAnswer(t, admitted)
			answered := rig.asRoleService(t, rig.guardedURL).start(t, passOf(t, passSession(passSender, "INFRA"),
				passEnvelope(passAdmittedRole, "agent", passSender, "admitted-"+id.New(), admitted)))
			testwait.Receive(t, "the hand-over admitted before the reconnect to run", kept)
			old, oldClosed := rig.pass.sub, rig.pass.closed
			rig.reconnectListener(t, true)
			testwait.Receive(t, "the reconnect hooks to reach the gate", gate.entered)
			gate.open()
			testwait.Receive(t, "SubscribeCore to start registration", before)
			var replacement *natsgo.Subscription
			if row.replaced {
				resumeBefore()
				replacement = testwait.Receive(t, "the replacement to bind before SubscribeCore returns", after)
				if old.IsValid() {
					t.Fatal("the previous subscription was not retired; the test proves nothing")
				}
			} else if !old.IsValid() {
				t.Fatal("the previous subscription was already invalid; the test proves nothing")
			}
			rig.pass.drain()
			testwait.Receive(t, "the previous subscription to close", oldClosed)
			if row.bindsBeforeWait {
				resumeBefore()
				replacement = testwait.Receive(t, "the replacement to bind after the stop", after)
			}
			if replacement != nil {
				rig.requireRefused(t, "a valid hand-over before the shutdown wait", listenerwire.CodeListenerStopping)
			}
			release()
			receivePassed(t, "the hand-over admitted before the reconnect", answered).
				require(t, "the hand-over admitted before the reconnect", http.StatusAccepted)
			if copies := rig.keptCopies(t, passAdmittedRole); len(copies) != 1 {
				t.Fatalf("the hand-over admitted before the reconnect stored %+v, want one copy", copies)
			}
			if !rig.pass.running.wait(testwait.Context(t)) {
				t.Fatal("the hand-over admitted before the reconnect still runs after its answer")
			}
			expired, cancel := context.WithCancel(context.Background())
			cancel()
			if rig.pass.await(expired) {
				t.Fatal("shutdown finished while a replacement subscription's installation was still outstanding")
			}
			if replacement == nil {
				resumeBefore()
				replacement = testwait.Receive(t, "the replacement to bind after its predecessor drained", after)
			}
			rig.requireRefused(t, "a valid hand-over after the installation wait expired", listenerwire.CodeListenerStopping)
			conn := rig.deps.client.Connection()
			if err := conn.PublishRequest(native.RolePassSubject, passLatchReply, []byte(`{}`)); err != nil {
				t.Fatalf("hold the replacement subscription's callback: %v", err)
			}
			testwait.Receive(t, "the replacement subscription's callback to be held", latch.entered)
			resumeAfter()
			rig.hooksSettled(t)
			if !replacement.IsDraining() {
				t.Fatal("the replacement that finished installation after the stop was not drained")
			}
			if rig.pass.await(expired) {
				t.Fatal("shutdown finished while the replacement subscription's callback was still outstanding")
			}
			latch.open()
			if !rig.pass.await(testwait.Context(t)) {
				t.Fatal("shutdown did not finish once the installation and its callback ended")
			}
			if replacement.IsValid() {
				t.Fatal("the replacement subscription still receives after shutdown finished")
			}
			if answer, err := rig.asRoleService(t, rig.guardedURL).ask(testwait.Context(t), []byte(`{}`)); !errors.Is(err, natsgo.ErrNoResponders) {
				t.Fatalf("a hand-over after the stop was answered %+v (%v), want no listener to take it", answer, err)
			}
		})
	}
}

func TestAStopAnswersAHandOverThatItsSubscriptionAlreadyHolds(t *testing.T) {
	t.Parallel()
	latch := newPassCallbackLatch()
	rig := newPassLifetimeRig(t, latch, func(*bus.Client) {})
	t.Cleanup(latch.open)
	sub := rig.pass.sub
	if err := rig.deps.client.Connection().PublishRequest(native.RolePassSubject, passLatchReply, []byte(`{}`)); err != nil {
		t.Fatalf("send the message that holds the callback: %v", err)
	}
	testwait.Receive(t, "the hand-over callback to be held", latch.entered)
	service := rig.asRoleService(t, rig.guardedURL)
	answered := service.start(t, passOf(t, passSession(passSender, "INFRA"),
		passEnvelope(passRole, "agent", passSender, "held-"+id.New(), "received before the stop")))
	testwait.Eventually(t, "the held subscription to have received the hand-over", func() bool {
		pending, _, err := sub.Pending()
		return err == nil && pending == 2
	})
	rig.pass.drain()
	latch.open()
	receivePassed(t, "a hand-over received before the stop", answered).require(t, "a hand-over received before the stop", http.StatusAccepted)
	if copies := rig.keptCopies(t, passRole); len(copies) != 1 {
		t.Fatalf("a hand-over received before the stop stored %+v, want one copy", copies)
	}
	if !rig.pass.await(testwait.Context(t)) {
		t.Fatal("shutdown did not finish once the hand-over received before the stop was answered")
	}
	if answer, err := service.ask(testwait.Context(t), []byte(`{}`)); !errors.Is(err, natsgo.ErrNoResponders) {
		t.Fatalf("a hand-over after the stop was answered %+v (%v), want no listener to take it", answer, err)
	}
	if gauge := subscribedGauge(rig.met); gauge != passNotSubscribed {
		t.Fatalf("a stopped listener that takes no hand-over shows %q, want %q", gauge, passNotSubscribed)
	}
}

func TestAStoppedHandOverSubscriptionIsNotRestoredByARecoveryThatStillRuns(t *testing.T) {
	t.Parallel()
	gate, latch := newPassHookGate(), newPassCallbackLatch()
	rig := newPassLifetimeRig(t, latch, gate.holdThenFail)
	t.Cleanup(gate.open)
	t.Cleanup(latch.open)
	const admitted = "admitted before the stop"
	kept, release := rig.holdAnAnswer(t, admitted)
	rig.reconnectListener(t, true)
	testwait.Receive(t, "the reconnect hooks to reach the earlier hook", gate.entered)
	rig.pass.settle(rig.pass.subscribe)
	if gauge := subscribedGauge(rig.met); gauge != passSubscribed {
		t.Fatalf("a confirmation while an earlier reconnect hook still runs shows %q, want %q; the test proves nothing", gauge, passSubscribed)
	}
	sub, closed := rig.pass.sub, rig.pass.closed
	service := rig.asRoleService(t, rig.guardedURL)
	active := service.start(t, passOf(t, passSession(passSender, "INFRA"),
		passEnvelope(passAdmittedRole, "agent", passSender, "active-"+id.New(), admitted)))
	testwait.Receive(t, "the hand-over admitted before the stop to run", kept)
	conn := rig.deps.client.Connection()
	if err := conn.PublishRequest(native.RolePassSubject, passLatchReply, []byte(`{}`)); err != nil {
		t.Fatalf("send the message that holds the callback: %v", err)
	}
	testwait.Receive(t, "the hand-over callback to be held", latch.entered)
	queued := service.start(t, passOf(t, passSession(passSender, "INFRA"),
		passEnvelope(passRole, "agent", passSender, "queued-"+id.New(), "queued before the stop")))
	testwait.Eventually(t, "the held subscription to have received the hand-over", func() bool {
		pending, _, err := sub.Pending()
		return err == nil && pending == 2
	})

	rig.pass.drain()
	latch.open()
	receivePassed(t, "the hand-over queued before the stop", queued).require(t, "the hand-over queued before the stop", http.StatusAccepted)
	testwait.Receive(t, "the stopped subscription to close", closed)
	gate.open()
	testwait.Receive(t, "the recovery to restore subscriptions and run the earlier hook again", gate.entered)
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the listener's subscriptions: %v", err)
	}
	late := encodedPass(t, passOf(t, passSession(passSender, "INFRA"),
		passEnvelope(passRole, "agent", passSender, "late-"+id.New(), "sent after the stopped subscription closed")))
	answer, err := service.ask(testwait.Context(t), late)
	if copies := rig.keptCopies(t, passRole); !errors.Is(err, natsgo.ErrNoResponders) || len(copies) != 1 {
		t.Fatalf("a hand-over after the stopped subscription closed was answered %+v (%v) and left %d stored copies, want no listener to take it and the queued hand-over's copy alone", answer, err, len(copies))
	}

	release()
	receivePassed(t, "the hand-over admitted before the stop", active).require(t, "the hand-over admitted before the stop", http.StatusAccepted)
	if copies := rig.keptCopies(t, passAdmittedRole); len(copies) != 1 {
		t.Fatalf("the hand-over admitted before the stop stored %+v, want one copy", copies)
	}
	if !rig.pass.await(testwait.Context(t)) {
		t.Fatal("shutdown did not finish once the hand-overs received before the stop were answered")
	}
}

func TestAStopDuringAnInstallationThatFailsLeavesNoSubscriptionForTheNextConnection(t *testing.T) {
	t.Parallel()
	restored := make(chan *natsgo.Conn, 4)
	rig := newPassLifetimeRig(t, io.Discard, func(client *bus.Client) {
		client.AddReconnectHook(func(_ context.Context, conn *natsgo.Conn) error {
			restored <- conn
			return nil
		})
	})
	client := rig.deps.client
	ended, stopped := client.Connection(), make(chan struct{})
	stop := sync.OnceFunc(func() {
		rig.pass.drain()
		ended.Close()
		close(stopped)
	})
	t.Cleanup(client.BeforeCoreSubscriptionForTest(stop))
	if err := ended.ForceReconnect(); err != nil {
		t.Fatalf("reconnect the listener: %v", err)
	}
	testwait.Receive(t, "the stop and the end of the connection while the replacement is being installed", stopped)
	for next := ended; next == ended; {
		next = testwait.Receive(t, "the recovery to restore its subscriptions on the next connection", restored)
	}
	if err := client.Connection().FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the listener's subscriptions: %v", err)
	}
	late := encodedPass(t, passOf(t, passSession(passSender, "INFRA"),
		passEnvelope(passRole, "agent", passSender, "late-"+id.New(), "sent after the stop")))
	if answer, err := rig.asRoleService(t, rig.guardedURL).ask(testwait.Context(t), late); !errors.Is(err, natsgo.ErrNoResponders) {
		t.Fatalf("a hand-over after the stop was answered %+v (%v), want no listener to take it", answer, err)
	}
	if !rig.pass.await(testwait.Context(t)) {
		t.Fatal("the stop did not end")
	}
}
