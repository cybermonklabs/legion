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

// TestAForwardMayHaveStoredOnlyWhereItWasSent: a role send whose window ends after a forward that
// failed with no refusal answers 503 maybe_stored only where that forward may have reached the
// stream (forwardMayHaveStored, as the bus's own sendUnanswered reads it). A request the bus
// refused unsent - its connection lost before anything of it left (bus.RequestUnsent) - stored
// nothing, so a send whose only forward failed so answers 504, and Dispatch records no "may have
// landed". The case is a real one: a publish on a client whose connection nats.go closed, made
// under the caller's lock (bus.WithLockHeld), which the bus answers at once with the loss, unsent;
// the row requires the bus to read it unsent before it reads forwardMayHaveStored, so a change in
// what the bus answers fails the row and does not pass it. The controls: a loss of a request that
// was sent, and a deadline with no answer, may each have stored; no responders stored nothing.
func TestAForwardMayHaveStoredOnlyWhereItWasSent(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	client, err := bus.Connect([]string{url}, bus.WithName(t.Name()))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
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
