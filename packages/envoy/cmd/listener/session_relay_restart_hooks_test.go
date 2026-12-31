//go:build testhooks

package main

import (
	"context"
	"sync"
	"testing"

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
