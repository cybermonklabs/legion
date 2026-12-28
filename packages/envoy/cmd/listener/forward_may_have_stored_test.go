package main

import (
	"context"
	"errors"
	"fmt"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAForwardMayHaveStoredOnlyWhereItWasSent(t *testing.T) {
	t.Parallel()
	server, url := testnats.Start(t)
	client, err := bus.Connect([]string{url}, bus.WithName(t.Name()))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	// The client's own recovery cannot finish on a frozen server, so the publish finds no connection.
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
