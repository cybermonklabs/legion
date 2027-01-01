package main

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A start whose bus is down still starts, and takes no owner for gone: it would take documents from
// processes that live.
func TestOnlyAStartWithoutNATSReadsAnOwnerAsGone(t *testing.T) {
	t.Parallel()
	for name, start := range map[string]struct {
		natsDisabled bool
		want         error
	}{
		"NATS is off":  {true, roombus.ErrOwnerGone},
		"NATS is down": {false, envoybus.ErrReconnecting},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			state := &startupState{
				env:         bootEnvironment(nil),
				boot:        bootConfig{NATSDisabled: start.natsDisabled},
				envoyConfig: &config.EnvoyConfig{Envoy: config.EnvoySection{NatsURLs: []string{localNATS}}},
			}
			transport := state.connectRooms(auth.SingleSigningKey(multiprocessSigningKey))
			t.Cleanup(state.closeRooms)
			if err := roombus.New(transport, "asker", roombus.Options{}).Probe(t.Context(), "owner"); !errors.Is(err, start.want) {
				t.Errorf("a probe of another process ended with %v, want %v", err, start.want)
			}
		})
	}
}

func TestEachExitClosesTheRooms(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(*startupState){
		"an idle stop":   func(state *startupState) { state.normalIdleContinuation().normalIdle() },
		"any other exit": func(state *startupState) { state.closeExitClients(func() {}) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			state := &startupState{
				env:         bootEnvironment(nil),
				envoyConfig: &config.EnvoyConfig{Envoy: config.EnvoySection{NatsURLs: []string{localNATS}}},
			}
			state.connectRooms(auth.SingleSigningKey(multiprocessSigningKey))
			t.Cleanup(state.closeRooms)
			end(state)
			if err := state.rooms.Publish("dispatch.rooms.doc-1.relay", nil); !errors.Is(err, envoybus.ErrClosed) {
				t.Errorf("a publish on the rooms after the exit ended with %v, want %v", err, envoybus.ErrClosed)
			}
		})
	}
}

func TestTheRoomsCloseInThePrivateProjectsWindow(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Time{})
	due := fake.Now().Add(natsExitCloseBound)
	release, ended := make(chan struct{}), make(chan struct{})
	defer close(release)
	stuck := func(client string) func() {
		return func() { closeNATSOnExit(fake, natsExitClient{client, func() { <-release }}) }
	}
	go func() {
		defer close(ended)
		closeTogether(stuck("private-projects"), stuck("rooms"))
	}()
	fake.AwaitArmedCountAt(t, "the bound of both closes", due, 2)
	fake.Set(due)
	testwait.Receive(t, "the exit to go on when the one bound ends", ended)
}
