package api

import (
	"context"

	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func newEventStreamRelay(s *server, lifetime context.Context) *core.EventStreamRelay {
	return &core.EventStreamRelay{Server: s.Server, Lifetime: lifetime}
}

func (s *server) takeBootMark() {
	if s.Deps.Store == nil || s.Deps.Store.Pool == nil {
		return
	}
	s.BootMark = make(chan struct{})
	if !s.ReadWork.Go(func() {
		defer close(s.BootMark)
		mark, err := s.Horizon().Mark(s.Lifetime)
		if err != nil {
			if s.Lifetime.Err() == nil {
				slog.Warn("dispatch: could not take the event log's boot mark; readers of the event log mark it themselves", "error", err)
			}
			return
		}
		s.EventMarks.SetBoot(mark)
	}) {
		close(s.BootMark)
	}
}
