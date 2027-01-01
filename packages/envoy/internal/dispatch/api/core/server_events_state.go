package core

import (
	"context"
	"errors"
	"log/slog"
	"sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type ServerEventState struct {
	HorizonOnce     sync.Once         `json:"-" dispatch:"private"`
	EventHorizon    *events.Horizon   `json:"-" dispatch:"private"`
	HorizonObserver duty.Work         `json:"-" dispatch:"private"`
	BootMark        chan struct{}     `json:"-" dispatch:"private"`
	EventMarks      events.EventMarks `json:"-" dispatch:"private"`
}

func NewEventStreamRelay(s *Server, lifetime context.Context) *events.EventStreamRelay {
	deps := events.RelayDeps{
		Horizon:  s.Horizon,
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

func (s *Server) Horizon() *events.Horizon {
	s.HorizonOnce.Do(func() {
		pool, err := s.Deps.Store.Pool.Horizon()
		if err != nil && !errors.Is(err, store.ErrPoolClosed) {
			slog.Error("dispatch: could not open the event horizon's pool; the event log's live readers observe through the shared request pool, behind the API's requests, until the process restarts",
				"error", err)
		}
		if err == nil {
			s.EventHorizon = events.NewHorizon(pool)
		} else {
			s.EventHorizon = events.NewHorizon(s.Deps.Store.Pool)
		}
		s.EventHorizon.PersistProven()
		s.EventHorizon.SetStallWarning(s.Deps.HorizonStallAfter, s.Deps.HorizonWarnEvery)
		s.EventHorizon.SetClock(s.Deps.HorizonClock)
	})
	return s.EventHorizon
}
