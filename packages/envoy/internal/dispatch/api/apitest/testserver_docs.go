//go:build testhooks

package apitest

import (
	"cmp"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type DocsTestOptions struct {
	LeavesOwedSettlements bool
	DocumentTestHooks     docs.TestHooks
	DeferBlockIndexBlocks int
	Persistence           func(*store.Store) docs.VersionedStore
	DocumentSocket        bool
	DocumentLogger        *slog.Logger
	BrowserPeers          bool
	NoCompactionQueue     bool
	DocumentRoomIdle      time.Duration
	RoomIdleClock         clock.Clock
	OpenDocumentsLimit    int64
	Rooms                 roombus.Transport
	RoomQueryDeadline     clock.Deadline

	AfterConditionalEditAdmission func(artifactID string)
	AfterSettleVersionWrite       func(room string) error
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
	deps.NoCompactionQueue = options.NoCompactionQueue
	deps.TestHooks = options.DocumentTestHooks
	deps.RoomIdleTimeout = options.DocumentRoomIdle
	deps.RoomIdleClock = options.RoomIdleClock
	deps.OpenDocumentsLimit = options.OpenDocumentsLimit
	deps.Rooms = options.Rooms
	deps.RoomQueryDeadline = options.RoomQueryDeadline
	return deps
}

func DocsTestServiceHooks(options DocsTestOptions, service *docs.Service) {
	if options.AfterConditionalEditAdmission != nil {
		service.AfterConditionalEditAdmissionForTest(options.AfterConditionalEditAdmission)
	}
	if options.AfterSettleVersionWrite != nil {
		service.AfterSettleVersionWriteForTest(options.AfterSettleVersionWrite)
	}
}
