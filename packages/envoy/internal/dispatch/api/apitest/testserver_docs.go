//go:build testhooks

package apitest

import (
	"cmp"
	"log/slog"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type DocsTestOptions struct {
	LeavesOwedSettlements bool
	DocumentTestHooks     docs.TestHooks
	DeferBlockIndexBlocks int
	BlockIndexBatch       int
	Persistence           func(*store.Store) docs.VersionedStore
	DocumentSocket        bool
	DocumentLogger        *slog.Logger
	BrowserPeers          bool
	NoCompactionQueue     bool
	DocumentRoomIdle      time.Duration
	Rooms                 roombus.Transport
	RoomQueryDeadline     clock.Deadline

	AfterSettleVersionWrite func(room string) error
}

func DocsTestPersistence(options DocsTestOptions, database *store.Store) docs.VersionedStore {
	if options.Persistence == nil {
		return nil
	}
	return options.Persistence(database)
}

func DocsTestSocketIdentity(options DocsTestOptions, database *store.Store) identity.Identity {
	if !options.DocumentSocket && !options.BrowserPeers {
		return nil
	}
	return HeaderIdentity(database)
}

func DocsTestServiceDeps(options DocsTestOptions, deps docs.Deps) docs.Deps {
	deps.Logger = cmp.Or(options.DocumentLogger, deps.Logger)
	deps.DeferBlockIndexBlocks = options.DeferBlockIndexBlocks
	deps.BlockIndexBatch = options.BlockIndexBatch
	deps.NoCompactionQueue = options.NoCompactionQueue
	deps.TestHooks = options.DocumentTestHooks
	deps.RoomIdleTimeout = options.DocumentRoomIdle
	deps.Rooms = cmp.Or(options.Rooms, roombus.None())
	deps.RoomQueryDeadline = options.RoomQueryDeadline
	return deps
}

func DocsTestServiceHooks(options DocsTestOptions, service *docs.Service) {
	if options.AfterSettleVersionWrite != nil {
		service.AfterSettleVersionWriteForTest(options.AfterSettleVersionWrite)
	}
}
