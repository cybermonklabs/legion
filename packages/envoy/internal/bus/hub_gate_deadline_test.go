package bus

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsversion"
)

func TestACachedHubVerdictNeedsNoConnectionLock(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	hold := testnats.StartHandshakeHold(t, uri)
	client := serverClient(t, hold.URL())
	gate := NewHubGateForTest(t, natsversion.ServiceCatchUp, natsversion.HubRule{Minimum: "2.0.0"}, client)
	if err := gate.Serving(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	release := hold.HoldWriteLockUnfrozen(t, client.Connection())
	defer release()
	ctx, cancel := context.WithTimeout(testwait.Context(t), 5*time.Second)
	defer cancel()
	answered := make(chan error, 1)
	go func() { answered <- gate.Serving(ctx) }()
	select {
	case err := <-answered:
		if err != nil || ctx.Err() != nil {
			t.Fatalf("the cached passing verdict answered %v with context %v, want an immediate pass", err, ctx.Err())
		}
	case <-ctx.Done():
		t.Fatal("the cached verdict waited for the connection lock until its deadline")
	}
	testnats.RequireLockHeld(t, client.Connection())
}

func TestAHubCheckEndsAtItsDeadlineDuringAnotherConnectionsHandshake(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	hold := testnats.StartHandshakeHold(t, uri)
	other := serverClient(t, hold.URL(), WithReconnectWait(10*time.Millisecond))
	healthy := serverClient(t, uri, WithoutReconnect())
	gate := NewHubGateForTest(t, natsversion.ServiceCatchUp, natsversion.HubRule{Minimum: "2.0.0"}, healthy, other)
	if err := gate.Serving(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	hold.HoldReconnect(t, other.Connection())
	t.Cleanup(hold.Release)
	for range 5 {
		ctx, cancel := context.WithTimeout(testwait.Context(t), 20*time.Millisecond)
		answered := make(chan error, 1)
		go func() { answered <- gate.Serving(ctx) }()
		select {
		case err := <-answered:
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("the new socket's unfinished handshake answered %v, want its own deadline", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("the gate still waited five seconds after a 20 ms deadline")
		}
		cancel()
	}
	testnats.RequireLockHeld(t, other.Connection())
	hold.Release()
	untilReconnected(t, other.Connection())
	if err := gate.Serving(testwait.Context(t)); err != nil {
		t.Fatalf("the gate after the permitted reconnect: %v", err)
	}
}
