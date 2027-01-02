package core

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func (s *Server) HighestEventID(ctx context.Context) func() (int64, error) {
	return func() (int64, error) { return events.HighestID(ctx, s.Deps.Store.Pool) }
}

func (s *Server) ReadOwnerEventsV2(ctx context.Context, who model.Actor, owner Owner, read OwnerEventsRead) (Page[model.Event], error) {
	selection, where, arguments, counted, err := OwnerEventsPage(ctx, owner, read)
	if err != nil {
		return Page[model.Event]{}, err
	}
	var total int
	if err := s.Deps.Store.Pool.QueryRow(ctx, `select count(*) from events e`+where, counted...).Scan(&total); err != nil {
		return Page[model.Event]{}, fmt.Errorf("count the owner's events: %w", err)
	}
	arguments = append(arguments, refs.VisibilityArg(who))
	events, err := AnswerEvents(s.ReadEventPage(ctx, who, scopedEventRows, eventScopedSelect.At(len(arguments))+selection, arguments...))
	if err != nil {
		return Page[model.Event]{}, err
	}
	return NewPage(events, total, read.Page), nil
}
