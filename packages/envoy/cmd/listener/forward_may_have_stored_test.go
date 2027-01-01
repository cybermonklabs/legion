package main

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

func TestAForwardMayHaveStoredOnlyWhereItWasSent(t *testing.T) {
	t.Parallel()
	server, url := testnats.Start(t)
	client, err := bus.Connect([]string{url}, bus.WithName(t.Name()))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	hold := testnats.StartHandshakeHold(t, url)
	waiting, err := bus.Connect([]string{hold.URL()}, bus.WithName(t.Name()+"-waiting"))
	if err != nil {
		t.Fatalf("connect through the handshake hold: %v", err)
	}
	t.Cleanup(waiting.Close)
	ended, end := context.WithCancel(bus.WithLockHeld(testwait.Context(t)))
	end()
	release := hold.HoldWriteLockUnfrozen(t, waiting.Connection())
	_, beforeSend := waiting.StartRequestStoredWithin(ended, "notifications.agent.ses_may_have_stored", listenerTestEnvelope("notifications.role.may-have-stored", "ended-before-send"), "may-have-stored-2", bus.Keep{})
	release()
	if !errors.Is(beforeSend, context.Canceled) {
		t.Fatalf("a forward whose reads before its send wait for nats.go's lock as its caller cancels it answered %v, want the cancel", beforeSend)
	}
	t.Cleanup(server.Freeze(t))
	client.Connection().Close()
	item := listenerTestEnvelope("notifications.role.may-have-stored", "may-have-stored")
	unsent := client.PublishStoredAs(bus.WithLockHeld(testwait.Context(t)), "notifications.agent.ses_may_have_stored", item, "may-have-stored-1")
	if !errors.Is(unsent, bus.ErrRequestLostWithConnection) || !bus.RequestUnsent(unsent) {
		t.Fatalf("a publish on a closed connection under the caller's lock answered %v (unsent: %t), want the loss, unsent", unsent, bus.RequestUnsent(unsent))
	}
	for _, row := range []struct {
		name string
		err  error
		want bool
	}{
		{"case: a forward the bus refused unsent", unsent, false},
		{"case: a forward that ended before its send while nats.go's lock was held", beforeSend, false},
		{"control: a forward lost with its connection after its send", fmt.Errorf("forward: %w", bus.ErrRequestLostWithConnection), true},
		{"control: a forward whose acknowledgement did not come by the deadline", fmt.Errorf("forward: %w", context.DeadlineExceeded), true},
		{"control: a forward nothing took", fmt.Errorf("forward: %w", natsgo.ErrNoResponders), false},
	} {
		if got := forwardMayHaveStored(row.err); got != row.want {
			t.Errorf("%s: forwardMayHaveStored(%v) = %t, want %t", row.name, row.err, got, row.want)
		}
	}
}
