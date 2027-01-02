package core

import (
	"context"
	"errors"
	"log/slog"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type ServerEventState struct {
	HorizonOnce     sync.Once       `json:"-" dispatch:"private"`
	EventHorizon    *events.Horizon `json:"-" dispatch:"private"`
	liveHorizonOnce sync.Once
	liveHorizon     *events.Horizon
	HorizonObserver duty.Work         `json:"-" dispatch:"private"`
	BootMark        chan struct{}     `json:"-" dispatch:"private"`
	EventMarks      events.EventMarks `json:"-" dispatch:"private"`
}

func NewEventStreamRelay(s *Server, lifetime context.Context) *events.EventStreamRelay {
	deps := events.RelayDeps{
		Horizon:  s.LiveHorizon,
		Marks:    &s.EventMarks,
		BootMark: s.BootMark,
		ReadLog: func(ctx context.Context, after, through int64, limit int) (page, stored []model.Event, log string, err error) {
			return s.readEventsAfterIDOnLog(ctx, model.Actor{}, after, through, limit)
		},
		ReadAhead: func(ctx context.Context, after int64, ids []int64, limit int) (found []model.Event, log string, err error) {
			return s.readEventsAhead(ctx, lifetime, after, ids, limit)
		},
		Encode:       EncodeLiveEvent,
		PageLimit:    MaxEventReplay,
		Log:          s.Log,
		ShuttingDown: ErrShuttingDown,
	}
	if s.Deps.Store != nil {
		deps.Pool = s.Deps.Store.Pool
	}
	return events.NewEventStreamRelay(deps, lifetime)
}

// LiveHorizon is the event log's safe horizon as the live views and the relay of events read it, on the
// live pages' pool. A request reads Horizon instead: with one for both, a live page would wait for an
// observation that a request began and that waits for a connection of a request's. Where the process has
// no such pool open, it is Horizon.
func (s *Server) LiveHorizon() *events.Horizon {
	s.liveHorizonOnce.Do(func() {
		if !s.Deps.Store.Pool.LiveOpen() {
			s.liveHorizon = s.Horizon()
			return
		}
		s.liveHorizon = s.observing(events.NewHorizon(s.Deps.Store.Pool.Live()).Named("live"))
	})
	return s.liveHorizon
}

func (s *Server) observing(horizon *events.Horizon) *events.Horizon {
	horizon.PersistProven()
	horizon.SetStallWarning(s.Deps.HorizonStallAfter, s.Deps.HorizonWarnEvery)
	horizon.SetClock(s.Deps.HorizonClock)
	return horizon
}

func (s *Server) Horizon() *events.Horizon {
	s.HorizonOnce.Do(func() {
		pool, err := s.Deps.Store.Pool.Horizon()
		if err != nil && !errors.Is(err, store.ErrPoolClosed) {
			slog.Error("dispatch: could not open the event horizon's pool; the requests that read up to the safe horizon observe through the system pool, behind the API's requests, until the process restarts",
				"error", err)
		}
		if err == nil {
			s.EventHorizon = s.observing(events.NewHorizon(pool))
		} else {
			s.EventHorizon = s.observing(events.NewHorizon(s.Deps.Store.Pool))
		}
	})
	return s.EventHorizon
}
