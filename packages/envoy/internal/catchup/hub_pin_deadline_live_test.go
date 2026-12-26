//go:build natslive

package catchup

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsversion"
)

func TestAHealthyPinDoesNotWaitPastItsDeadlineOnAnotherConnectionsLock(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	noEnv := func(string) (string, bool) { return "", false }
	hold := testnats.StartHandshakeHold(t, uri)
	other, err := bus.Connect([]string{hold.URL()}, bus.WithEnvironment(noEnv), bus.WithoutStreamSubjects(), bus.WithReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(other.Close)
	pin, err := bus.Connect([]string{uri}, bus.WithEnvironment(noEnv), bus.WithoutStreamSubjects(), bus.WithoutReconnect())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pin.Close)
	s := newFormGateService(t, uri, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.store, s.answer, s.pinnedClient = other, pin, pin
	s.hubGate = func(service natsversion.Service, clients ...*bus.Client) *bus.HubGate {
		return bus.NewHubGateForTest(t, service, natsversion.HubRule{Minimum: "2.0.0"}, clients...)
	}
	if !s.checkHub(testwait.Context(t)) {
		t.Fatal("the initial hub check refused the permitted servers")
	}
	release := hold.HoldWriteLockUnfrozen(t, other.Connection())
	ctx, cancel := context.WithTimeout(testwait.Context(t), 5*time.Second)
	answered := make(chan bool, 1)
	go func() { answered <- s.checkHub(ctx) }()
	select {
	case passes := <-answered:
		if !passes || ctx.Err() != nil {
			t.Errorf("the cached hub check answered %t at %v while the pin stayed healthy", passes, ctx.Err())
		}
	case <-ctx.Done():
		t.Error("the healthy pin's cached hub check waited for another connection's lock")
	}
	cancel()
	testnats.RequireLockHeld(t, other.Connection())
	release()
	hold.HoldReconnect(t, other.Connection())
	t.Cleanup(hold.Release)
	ctx, cancel = context.WithTimeout(testwait.Context(t), 40*time.Millisecond)
	defer cancel()
	go func() { answered <- s.checkHub(ctx) }()
	select {
	case passes := <-answered:
		if !passes {
			t.Error("a context-ended hub check discarded the held passing verdict")
		}
	case <-time.After(5 * time.Second):
		t.Error("the healthy pin still waited for another connection's handshake five seconds after a 40 ms bound")
	}
	testnats.RequireLockHeld(t, other.Connection())
	hold.Release()
}
