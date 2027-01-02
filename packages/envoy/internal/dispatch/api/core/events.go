package core

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

func (s *Server) ReadEvents(ctx context.Context, who model.Actor, owner Owner, options EventListOptions) ([]model.Event, error) {
	page, arguments, err := EventPage(ctx, owner, options)
	if err != nil {
		return nil, err
	}
	arguments = append(arguments, refs.VisibilityArg(who))
	return AnswerEvents(s.ReadEventPage(ctx, who, scopedEventRows, eventScopedSelect.At(len(arguments))+page, arguments...))
}

func (s *Server) readEventsAfterIDOnLog(ctx context.Context, who model.Actor, after, through int64, limit int) (page, stored []model.Event, log string, err error) {
	stored, planViewer, err := readStoredEvents(ctx, s.Deps.Store.Pool, eventLogRows, &log, events.OnLog(EventsAfterIDSQL(NoRecordVisibility, "")), after, through, limit)
	if err != nil {
		return nil, nil, "", err
	}
	page = slices.Clone(stored)
	if err := s.fillEventPage(ctx, s.eventReads(), who, page, planViewer); err != nil {
		return nil, nil, "", err
	}
	return page, stored, log, nil
}

func (s *Server) readEventsAhead(ctx, lifetime context.Context, after int64, ids []int64, limit int) (found []model.Event, log string, err error) {
	conn, err := s.Deps.Store.Pool.AcquireJudged(ctx)
	if err != nil {
		return nil, "", err
	}
	ctx, unmark := poolguard.HoldsConnection(ctx)
	defer unmark()
	defer func() {
		closing := conn.Closing()
		conn.Release()
		if closing == nil {
			return
		}
		select {
		case <-closing:
		case <-lifetime.Done():
		}
	}()
	found, _, err = readStoredEvents(ctx, conn, PlainEventRows, &log, events.OnLog(`with picked as materialized (
		(select e.id from events e where e.id > $1 order by e.id limit $2)
		union all
		select e.id from events e where e.id = any($3::bigint[])
	) `+EventSelect+`
		where e.id = any(array(select id from picked))
	`), after, limit, ids)
	return found, log, err
}

// ReadEventLog is ReadEventRows for a statement that selects EventLogSelect. The access that chose
// the page's recorded plans also decides what their reader sees of them.
func (s *Server) ReadEventLog(ctx context.Context, who model.Actor, query string, arguments ...any) ([]model.Event, error) {
	return s.ReadEventPage(ctx, who, eventLogRows, query, arguments...)
}

func (s *Server) eventReads() eventReads {
	return eventReads{Rows: s.Deps.Store.Pool, Posts: s.Deps.Store.Pool, Asks: s.AskReads()}
}

func (s *Server) ReadEventPage(ctx context.Context, who model.Actor, kind eventRows, query string, arguments ...any) ([]model.Event, error) {
	return s.readEventPage(ctx, s.eventReads(), who, kind, query, arguments...)
}

// ReadEventRowsFor reads the rows of query, a statement of EventSelect, on the request pool, as viewer. Each event comes as the log
// holds it, with what every page adds to an event, and its thread_logins names to a limited member only the people that a list of events
// names to them. Its caller still cuts the rest for its reader. Three facts are read as the tables' owner: which event opened an ask, how
// many things refer to the ask, and whether the post of an event was edited or deleted.
func (s *Server) ReadEventRowsFor(ctx context.Context, viewer model.Viewer, query string, arguments ...any) ([]model.Event, error) {
	reading := store.WithViewer(WithHeldViewer(ctx, *model.ServerViewer), StoreViewerOf(viewer))
	var read []model.Event
	if err := s.Deps.Requests.Pool.InSnapshot(reading, func(tx pgx.Tx) error {
		return store.AsOwnerIn(reading, tx, store.OwnerReadsPostMarks, func(owner store.Queryer) (err error) {
			reads := eventReads{Rows: tx, Posts: owner, Asks: s.AskReads().InRead(tx)}
			read, err = s.readEventPage(reading, reads, model.Actor{}, PlainEventRows, query, arguments...)
			return err
		})
	}); err != nil {
		return nil, err
	}
	return read, s.filterEventThreadLogins(WithHeldViewer(ctx, viewer), read)
}

func (s *Server) readEventPage(ctx context.Context, reads eventReads, who model.Actor, kind eventRows, query string, arguments ...any) ([]model.Event, error) {
	events, planViewer, err := readStoredEvents(ctx, reads.Rows, kind, nil, query, arguments...)
	if err != nil {
		return nil, err
	}
	if err := s.fillEventPage(ctx, reads, who, events, planViewer); err != nil {
		return nil, err
	}
	return events, nil
}

func (s *Server) fillEventPage(ctx context.Context, reads eventReads, who model.Actor, events []model.Event, planViewer *model.Viewer) error {
	if err := reads.AttachAskEventFields(ctx, who, events); err != nil {
		return err
	}
	if err := reads.AttachPostMarks(ctx, events); err != nil {
		return err
	}
	if err := s.filterEventThreadLogins(ctx, events); err != nil {
		return err
	}
	if viewer, held := ViewerFrom(ctx); held {
		if planViewer == nil {
			planViewer = &viewer
		}
		if err := s.projectEventPage(ctx, events, viewer, *planViewer, s.EventSeesUnknownReplySource(ctx, viewer)); err != nil {
			return err
		}
	}
	if route, mounted := MountedRoute(ctx); mounted && route.Version == ApiV1 {
		return dropIssueEligibility(events)
	}
	return nil
}
