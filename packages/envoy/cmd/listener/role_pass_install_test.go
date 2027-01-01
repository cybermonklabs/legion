//go:build testhooks

package main

import (
	"context"
	"errors"
	"io"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func TestAStopWaitsForAHandOverSubscriptionWhoseInstallationHasNotReturned(t *testing.T) {
	t.Parallel()
	onEachHandOver(t, func(t *testing.T, question bool) {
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
				rig := newPassLifetimeRig(t, question, latch, gate.hold)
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
				held, release := rig.holdAdmitted(t, passAdmittedRole)
				service := rig.asRoleService(t, rig.guardedURL)
				admitted := rig.startHandOver(t, service, passAdmittedRole, "admitted before the reconnect")
				testwait.Receive(t, "the hand-over admitted before the reconnect to run", held)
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
					const early = "a valid hand-over before the shutdown wait"
					rig.requireTurnedAway(t, service, early, listenerwire.CodeListenerStopping)
					rig.requireNothingServed(t, early)
				}
				release()
				rig.requireEndedServed(t, admitted, passAdmittedRole, "the hand-over admitted before the reconnect")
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
				const late = "a valid hand-over after the installation wait expired"
				rig.requireTurnedAway(t, service, late, listenerwire.CodeListenerStopping)
				rig.requireNothingServedBeside(t, 1, late)
				if err := rig.deps.client.Connection().PublishRequest(rig.pass.subject, passLatchReply, []byte(`{}`)); err != nil {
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
				rig.requireNoneTaken(t)
			})
		}
	})
}

func TestAStoppedHandOverSubscriptionIsNotRestoredByARecoveryThatStillRuns(t *testing.T) {
	t.Parallel()
	onEachHandOver(t, func(t *testing.T, question bool) {
		gate, latch := newPassHookGate(), newPassCallbackLatch()
		rig := newPassLifetimeRig(t, question, latch, gate.holdThenFail)
		t.Cleanup(gate.open)
		t.Cleanup(latch.open)
		held, release := rig.holdAdmitted(t, passAdmittedRole)
		rig.reconnectListener(t, true)
		testwait.Receive(t, "the reconnect hooks to reach the earlier hook", gate.entered)
		rig.pass.settle(rig.pass.subscribe)
		if !rig.pass.stands.Load() {
			t.Fatal("a confirmation while an earlier reconnect hook still runs is not shown; the test proves nothing")
		}
		sub, closed := rig.pass.sub, rig.pass.closed
		service := rig.asRoleService(t, rig.guardedURL)
		active := rig.startHandOver(t, service, passAdmittedRole, "admitted before the stop")
		testwait.Receive(t, "the hand-over admitted before the stop to run", held)
		conn := rig.deps.client.Connection()
		if err := conn.PublishRequest(rig.pass.subject, passLatchReply, []byte(`{}`)); err != nil {
			t.Fatalf("send the message that holds the callback: %v", err)
		}
		testwait.Receive(t, "the hand-over callback to be held", latch.entered)
		queued := rig.startHandOver(t, service, passRole, "queued before the stop")
		testwait.Eventually(t, "the held subscription to have received the hand-over", func() bool {
			pending, _, err := sub.Pending()
			return err == nil && pending == 2
		})

		rig.pass.drain()
		if rig.pass.stands.Load() {
			t.Fatal("a stopping listener still shows the subscription")
		}
		latch.open()
		rig.requireEndedServed(t, queued, passRole, "the hand-over queued before the stop")
		testwait.Receive(t, "the stopped subscription to close", closed)
		gate.open()
		testwait.Receive(t, "the recovery to restore subscriptions and run the earlier hook again", gate.entered)
		if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
			t.Fatalf("flush the listener's subscriptions: %v", err)
		}
		late := rig.handOver(t, passRole, "sent after the stopped subscription closed")
		if err := rig.serves(testwait.Context(t), service, late); !errors.Is(err, natsgo.ErrNoResponders) {
			t.Fatalf("a hand-over after the stopped subscription closed ended with %v, want no listener to take it", err)
		}

		release()
		rig.requireEndedServed(t, active, passAdmittedRole, "the hand-over admitted before the stop")
		if !rig.pass.await(testwait.Context(t)) {
			t.Fatal("shutdown did not finish once the hand-overs received before the stop were answered")
		}
	})
}

func TestAStopAnswersAHandOverThatItsSubscriptionAlreadyHolds(t *testing.T) {
	t.Parallel()
	onEachHandOver(t, func(t *testing.T, question bool) {
		latch := newPassCallbackLatch()
		rig := newPassLifetimeRig(t, question, latch, func(*bus.Client) {})
		t.Cleanup(latch.open)
		sub := rig.pass.sub
		if err := rig.deps.client.Connection().PublishRequest(rig.pass.subject, passLatchReply, []byte(`{}`)); err != nil {
			t.Fatalf("send the message that holds the callback: %v", err)
		}
		testwait.Receive(t, "the hand-over callback to be held", latch.entered)
		service := rig.asRoleService(t, rig.guardedURL)
		ended := rig.startHandOver(t, service, passRole, "received before the stop")
		testwait.Eventually(t, "the held subscription to have received the hand-over", func() bool {
			pending, _, err := sub.Pending()
			return err == nil && pending == 2
		})
		rig.pass.drain()
		latch.open()
		rig.requireEndedServed(t, ended, passRole, "a hand-over received before the stop")
		if !rig.pass.await(testwait.Context(t)) {
			t.Fatal("shutdown did not finish once the hand-over received before the stop was answered")
		}
		rig.requireNoneTaken(t)
		if rig.pass.stands.Load() {
			t.Fatal("a stopped listener that takes no hand-over shows its subscription as standing")
		}
	})
}

func TestAStopDuringAnInstallationThatFailsLeavesNoSubscriptionForTheNextConnection(t *testing.T) {
	t.Parallel()
	onEachHandOver(t, func(t *testing.T, question bool) {
		restored := make(chan *natsgo.Conn, 4)
		rig := newPassLifetimeRig(t, question, io.Discard, func(client *bus.Client) {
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
		rig.requireNoneTaken(t)
		if !rig.pass.await(testwait.Context(t)) {
			t.Fatal("the stop did not end")
		}
	})
}
