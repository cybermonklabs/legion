package core

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type ServerEventState struct {
	HorizonOnce     sync.Once         `json:"-" dispatch:"private"`
	EventHorizon    *events.Horizon   `json:"-" dispatch:"private"`
	HorizonObserver sync.WaitGroup    `json:"-" dispatch:"private"`
	BootMark        chan struct{}     `json:"-" dispatch:"private"`
	EventMarks      events.EventMarks `json:"-" dispatch:"private"`
}

func NewEventStreamRelay(s *Server, lifetime context.Context) *events.EventStreamRelay {
	deps := events.RelayDeps{
		Horizon:  s.Horizon,
		Marks:    &s.EventMarks,
		BootMark: s.BootMark,
		ReadLog: func(ctx context.Context, after int64, afterAt time.Time, through int64, limit int) ([]model.Event, error) {
			return s.readEventsAfterIDOnLog(AsServer(ctx), model.Actor{}, after, afterAt, through, limit)
		},
		Encode:       EncodeLiveEvent,
		PageLimit:    MaxEventReplay,
		Log:          s.Log,
		ShuttingDown: Errorf(apicode.ShuttingDown, "the server is shutting down"),
	}
	if s.Deps.System != nil {
		deps.Pool = s.Deps.System.Pool
	}
	return events.NewEventStreamRelay(deps, lifetime)
}

func (s *Server) Horizon() *events.Horizon {
	s.HorizonOnce.Do(func() {
		pool, err := s.Deps.System.Pool.Horizon()
		if err != nil && !errors.Is(err, store.ErrPoolClosed) {
			slog.Error("dispatch: could not open the event horizon's pool; the event log's live readers observe through the system pool, behind the server's other work, until the process restarts",
				"error", err)
		}
		if err == nil {
			s.EventHorizon = events.NewHorizon(pool)
		} else {
			s.EventHorizon = events.NewHorizon(s.Deps.System.Pool)
		}
		s.EventHorizon.PersistProven()
		s.EventHorizon.SetStallWarning(s.Deps.HorizonStallAfter, s.Deps.HorizonWarnEvery)
		s.EventHorizon.SetClock(s.Deps.HorizonClock)
	})
	return s.EventHorizon
}
