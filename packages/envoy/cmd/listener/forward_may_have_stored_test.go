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
		{"control: a forward lost with its connection after its send", fmt.Errorf("forward: %w", bus.ErrRequestLostWithConnection), true},
		{"control: a forward whose acknowledgement did not come by the deadline", fmt.Errorf("forward: %w", context.DeadlineExceeded), true},
		{"control: a forward nothing took", fmt.Errorf("forward: %w", natsgo.ErrNoResponders), false},
	} {
		if got := forwardMayHaveStored(row.err); got != row.want {
			t.Errorf("%s: forwardMayHaveStored(%v) = %t, want %t", row.name, row.err, got, row.want)
		}
	}
}
