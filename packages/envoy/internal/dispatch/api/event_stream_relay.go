package api

import (
	"context"

	"log/slog"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
)

func newEventStreamRelay(s *server, lifetime context.Context) *events.EventStreamRelay {
	return core.NewEventStreamRelay(s.Server, lifetime)
}

func (s *server) takeBootMark() {
	if s.Deps.Store == nil || s.Deps.Store.Pool == nil {
		return
	}
	s.BootMark = make(chan struct{})
	go func() {
		defer close(s.BootMark)
		mark, err := s.Horizon().Mark(s.Lifetime)
		if err != nil {
			if s.Lifetime.Err() == nil {
				slog.Warn("dispatch: could not take the event log's boot mark; readers of the event log mark it themselves", "error", err)
			}
			return
		}
		s.EventMarks.SetBoot(mark)
	}()
}
