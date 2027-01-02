package access

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type eventReplay struct {
	events   []events.RelayedEvent
	readFor  *model.Viewer
	complete bool
	start    int64
	after    int64
	lag      replayLag
}

type replayLag struct {
	events, bytes lagCount
}

func (lag replayLag) LogValue() slog.Value {
	var buffer [4]slog.Attr
	attrs := buffer[:0]
	if lag.events.measure != lagUnknown {
		attrs = append(attrs, slog.Int("events", lag.events.n))
	}
	attrs = append(attrs, slog.String("events_measure", lag.events.measure.String()))
	if lag.bytes.measure != lagUnknown {
		attrs = append(attrs, slog.Int("bytes", lag.bytes.n))
	}
	attrs = append(attrs, slog.String("bytes_measure", lag.bytes.measure.String()))
	return slog.GroupValue(attrs...)
}

type lagCount struct {
	n       int
	measure lagMeasure
}

func lagExactly(n int) lagCount { return lagCount{n: n, measure: lagExact} }
func lagAtLeast(n int) lagCount { return lagCount{n: n, measure: lagLowerBound} }

type lagMeasure uint8

const (
	lagUnknown lagMeasure = iota
	lagExact
	lagLowerBound
)

func (m lagMeasure) String() string {
	switch m {
	case lagExact:
		return "exact"
	case lagLowerBound:
		return "at_least"
	}
	return "unknown"
}

func (s *Server) resolveEventReplay(ctx context.Context, since *int64, subscription events.RelaySubscription, checked eventSubscriptionState, replacedFrom int64) (eventReplay, error) {
	published := subscription.Head
	atHead := eventReplay{start: checked.publicHead, after: published}
	if since == nil {
		if replacedFrom < 0 {
			return atHead, nil
		}
		return s.replayThrough(ctx, min(replacedFrom, checked.publicHead), subscription, checked.publicHead, false, -1)
	}
	if !checked.resumeHeld {
		return atHead, nil
	}
	resume := *since
	if resume > published {
		return eventReplay{complete: true, start: resume, after: resume, lag: replayLag{events: lagExactly(0), bytes: lagExactly(0)}}, nil
	}
	return s.replayThrough(ctx, resume, subscription, checked.publicHead, true, checked.behind)
}

func (s *Server) replayThrough(ctx context.Context, from int64, subscription events.RelaySubscription, publicHead int64, complete bool, behind int) (eventReplay, error) {
	published, publishedAt := subscription.Head, subscription.HeadAt
	if behind < 0 {
		if err := s.Deps.Store.Pool.QueryRow(ctx, `
			select count(*) from (select 1 from events e where e.id > $1 and e.id <= $2 and `+notControllerFeedSQL+` order by e.id limit $3) as behind
		`, from, published, maxLiveReplay+1).Scan(&behind); err != nil {
			return eventReplay{}, err
		}
	}
	if behind > maxLiveReplay {
		return eventReplay{start: publicHead, after: published, lag: replayLag{events: lagAtLeast(behind)}}, nil
	}
	lag := replayLag{events: lagExactly(behind)}
	viewer := socketViewer(ctx)
	limited := !access.SeesEveryRow(viewer)
	missed, err := s.loggedEvents(ctx, viewer, `
		where e.id >= least($1::bigint + 1, $2) and e.id <= $2 and (`+notControllerFeedSQL+` or e.id = $2)
		  and exists (select 1 from events c where c.id = $2 and c.created_at = $3)
		order by e.id asc limit $4
	`, from, published, publishedAt, maxLiveReplay+1)
	if err != nil {
		return eventReplay{lag: lag}, err
	}
	if published > 0 {
		if len(missed) == 0 || missed[len(missed)-1].ID != published {
			return eventReplay{lag: lag}, errSocketEventLogChanged
		}
		if from == published || missed[len(missed)-1].Type == model.ControllerFeedEventType {
			missed = missed[:len(missed)-1]
		}
	}
	if len(missed) != behind {
		return eventReplay{lag: lag}, errSocketEventLogChanged
	}
	replayed := make([]events.RelayedEvent, len(missed))
	for i, event := range missed {
		replayed[i].Event = event
	}
	var readFor *model.Viewer
	if limited {
		readFor = &viewer
		if err := s.readContent(ctx, viewer, replayed); err != nil {
			return eventReplay{lag: lag}, err
		}
	}
	size := 0
	for i := range replayed {
		if !limited {
			if replayed[i].Encoded, err = core.EncodeLiveEvent(replayed[i].Event); err != nil {
				return eventReplay{lag: lag}, err
			}
		}
		size += len(replayed[i].Encoded)
		if size > maxLiveReplayBytes {
			lag.bytes = lagAtLeast(size)
			return eventReplay{start: publicHead, after: published, lag: lag}, nil
		}
	}
	lag.bytes = lagExactly(size)
	return eventReplay{events: replayed, readFor: readFor, complete: complete, start: from, after: published, lag: lag}, nil
}

var loggedEventSQL = `select e.id, e.created_at, e.type, case when e.type in ('` + strings.Join(slices.Sorted(maps.Keys(judgedByPayload)), `', '`) +
	`') then e.payload end from events e`

func (s *Server) loggedEvents(ctx context.Context, viewer model.Viewer, where string, arguments ...any) ([]model.Event, error) {
	if access.SeesEveryRow(viewer) {
		return s.ReadEventRows(core.WithHeldViewer(ctx, *model.ServerViewer), model.Actor{}, core.EventSelect+where, arguments...)
	}
	rows, err := s.Deps.Store.Pool.Query(ctx, loggedEventSQL+where, arguments...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Event, error) {
		var event model.Event
		var payload []byte
		err := row.Scan(&event.ID, &event.CreatedAt, &event.Type, &payload)
		event.Payload = json.RawMessage(payload)
		return event, err
	})
}

func (s *Server) resumeEvents(ctx context.Context, previous <-chan struct{}, after int64) (events.RelaySubscription, eventReplay, eventsEnd) {
	next, err := s.EventRelay.Subscribe(ctx, liveEventsBuffer)
	if err != nil {
		return events.RelaySubscription{}, eventReplay{}, eventsEnd{reason: "could not subscribe to the event stream relay", err: err}
	}
	if next.Ended != previous {
		next.Cancel()
		return events.RelaySubscription{}, eventReplay{}, eventsEnd{reason: "the event relay ended during catch-up"}
	}
	checked, err := checkEventSubscription(ctx, s.Deps.Store.Pool, next.Head, &after)
	var end eventsEnd
	switch {
	case err != nil:
		end = eventsEnd{reason: "could not read the event log's head", err: err}
	case events.EventLogWasReset(next.Head, next.HeadAt, checked.newest, checked.cursorAt):
		end = eventsEnd{reason: "the event log was reset"}
	default:
		caughtUp, err := s.resolveEventReplay(ctx, &after, next, checked, -1)
		end = eventsEnd{err: err, lag: caughtUp.lag}
		switch {
		case err != nil:
			end.reason = "could not read the event log"
		case caughtUp.lag.events.measure == lagLowerBound:
			end.reason = "past the replay's event bound"
		case caughtUp.lag.bytes.measure == lagLowerBound:
			end.reason = "past the replay's byte bound"
		case !caughtUp.complete:
			end.reason = "the event log was reset"
		default:
			return next, caughtUp, eventsEnd{}
		}
	}
	through := next.Head
	end.through = &through
	next.Cancel()
	return events.RelaySubscription{}, eventReplay{}, end
}

type eventSubscriptionState struct {
	newest     int64
	cursorAt   *time.Time
	publicHead int64
	behind     int
	resumeHeld bool
}

func checkEventSubscription(ctx context.Context, q core.Queryer, cursor int64, since *int64) (eventSubscriptionState, error) {
	var checked eventSubscriptionState
	err := q.QueryRow(ctx, `
		select coalesce((select max(id) from events), 0), (select created_at from events where id = $1),
			(`+lastPublicEventIDSQL+` and e.id <= $1),
			case when $2::bigint is null or $2::bigint > $1 then -1
			else (select count(*) from (select 1 from events e where e.id > $2::bigint and e.id <= $1 and `+notControllerFeedSQL+` order by e.id limit $3) as b)::int end,
			coalesce($2::bigint, 0) = 0 or exists (select 1 from events where id = $2::bigint)
	`, cursor, since, maxLiveReplay+1).Scan(&checked.newest, &checked.cursorAt, &checked.publicHead, &checked.behind, &checked.resumeHeld)
	return checked, err
}
