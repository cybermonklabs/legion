package main

import (
	"context"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAStopWaitsForAHandOverSubscriptionWhoseInstallationHasNotReturned(t *testing.T) {
	t.Parallel()
	onEachHandOver(t, func(t *testing.T, question bool) {
		for _, oldValid := range []bool{true, false} {
			name := "the old subscription was already replaced"
			if oldValid {
				name = "the old subscription was still valid"
			}
			t.Run(name, func(t *testing.T) {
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
				old := rig.pass.sub
				rig.reconnect(t, guardedHub)
				testwait.Receive(t, "the reconnect hooks to reach the gate", gate.entered)
				gate.open()
				testwait.Receive(t, "SubscribeCore to start registration", before)
				var replacement *natsgo.Subscription
				if oldValid {
					if !old.IsValid() {
						t.Fatal("the previous subscription was already invalid; the test proves nothing")
					}
				} else {
					resumeBefore()
					replacement = testwait.Receive(t, "the replacement to bind before SubscribeCore returns", after)
					if old.IsValid() {
						t.Fatal("the previous subscription was not retired; the test proves nothing")
					}
				}
				rig.pass.drain()
				if oldValid {
					testwait.Receive(t, "the previous subscription to close", rig.pass.closed)
				}
				expired, cancel := context.WithCancel(context.Background())
				cancel()
				if rig.pass.await(expired) {
					t.Fatal("shutdown finished while a replacement subscription's installation was still outstanding")
				}
				if oldValid {
					resumeBefore()
					replacement = testwait.Receive(t, "the replacement to bind after its predecessor drained", after)
				}
				const late = "a valid hand-over after the installation wait expired"
				rig.requireTurnedAway(t, rig.asRoleService(t, rig.guardedURL), late)
				rig.requireNothingServed(t, late)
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
