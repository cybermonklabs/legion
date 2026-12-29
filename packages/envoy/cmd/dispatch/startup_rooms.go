package main

import (
	"log/slog"
	"sync"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
)

const roomKeysInfo = "dispatch document rooms v1"

// connectRooms is this process's way to the document rooms of the others. A bus that is down says
// nothing about whether an owner lives. Only DISPATCH_NATS_DISABLED, with which a deployment runs
// one process, reads each owner as gone, so that a restart takes over from its own earlier run.
func (state *startupState) connectRooms(keys auth.SigningKeys) roombus.Transport {
	if state.boot.NATSDisabled {
		return roombus.None()
	}
	rooms, err := envoybus.ConnectRooms("dispatch-rooms", state.envoyConfig.Envoy.NatsURLs, state.env.lookup, keys.Derive(roomKeysInfo))
	if err != nil {
		slog.Error("dispatch: connect the room bus", "error", err)
		state.exitBoot()
	}
	state.rooms = rooms
	return roombus.Over(rooms)
}

func (state *startupState) closeRooms() {
	if state.rooms == nil {
		return
	}
	closeNATSOnExit(clock.Real(), "rooms", func() {
		if err := state.rooms.Close(); err != nil {
			slog.Warn("dispatch: close the room bus", "error", err)
		}
	})
}

// closeTogether runs the closes at once, so that they share one natsExitCloseBound:
// shutdownExitReserve has no time for one more close in turn.
func closeTogether(closes ...func()) {
	var closing sync.WaitGroup
	for _, end := range closes {
		closing.Go(end)
	}
	closing.Wait()
}
