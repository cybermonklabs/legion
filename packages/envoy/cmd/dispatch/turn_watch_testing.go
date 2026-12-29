package main

import (
	"log/slog"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const outsideTurnLine = "dispatch: a transaction waited for an owner's lock outside its turn"

func logOutsideTurns() {
	var logged sync.Map
	store.WatchOwnerLocksForTest(func(seen store.TurnSighting) {
		if seen.InTurn {
			return
		}
		if _, known := logged.LoadOrStore(seen.Opener, true); !known {
			slog.Info(outsideTurnLine, "opener", seen.Opener, "what", seen.What)
		}
	})
}
