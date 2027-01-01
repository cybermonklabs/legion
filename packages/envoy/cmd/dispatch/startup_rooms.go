package main

import (
	"log/slog"
	"sync"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
)

func (state *startupState) connectRooms(keys auth.SigningKeys) roombus.Transport {
	if state.boot.NATSDisabled {
		return roombus.None()
	}
	rooms, err := envoybus.ConnectRooms("dispatch-rooms", state.envoyConfig.Envoy.NatsURLs, state.env.lookup, state.boot.NATSCredential, keys.Derive(roombus.KeysInfo), state.natsLogger(), state.natsTries.After(state.natsClient))
	if err != nil {
		slog.Error("dispatch: connect the room bus", "error", err)
		state.exitBoot()
	}
	state.rooms = rooms
	return roombus.Over(rooms)
}

func (state *startupState) roomSeal(keys auth.SigningKeys) envoybus.RoomSeal {
	seal, err := envoybus.NewRoomSeal(keys.Derive(roombus.KeysInfo))
	if err != nil {
		slog.Error("dispatch: make the seal of the document rooms", "error", err)
		state.exitBoot()
	}
	return seal
}

func (state *startupState) closeRooms() {
	if state.rooms == nil {
		return
	}
	closeNATSOnExit(clock.Real(), natsExitClient{"rooms", func() {
		if err := state.rooms.Close(); err != nil {
			slog.Warn("dispatch: close the room bus", "error", err)
		}
	}})
}

func closeTogether(closes ...func()) {
	var closing sync.WaitGroup
	for _, end := range closes {
		closing.Go(end)
	}
	closing.Wait()
}
