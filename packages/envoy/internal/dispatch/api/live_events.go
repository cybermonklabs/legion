package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	maxLiveReplay      = 3000
	maxLiveReplayBytes = 16 << 20
	liveEventsBuffer   = 64
)

func (s *server) startEventsView(ctx context.Context, stream liveStreamer, sub string, view LiveView, resume *EventsLiveResume) (liveSubscription, *LiveError) {
	if view.Window != nil || view.Query != nil || view.At != nil || view.SessionID != nil {
		refusal := liveRefusal(sub, "INVALID_FRAME", "an events view names its kind and nothing else")
		return nil, &refusal
	}
	var since *int64
	if resume != nil {
		value, err := strconv.ParseInt(resume.Since, 10, 64)
		if err != nil || value < 0 {
			refusal := liveRefusal(sub, "INVALID_FRAME", "resume.since must be a decimal event id")
			return nil, &refusal
		}
		since = &value
	}
	return s.startEventsSubscription(ctx, stream, sub, since), nil
}

func (s *server) startEventsSubscription(ctx context.Context, stream liveStreamer, sub string, since *int64) liveSubscription {
	return runSubscription(ctx, func(ctx context.Context) { s.feedEvents(ctx, stream, sub, since) })
}

func (s *server) feedEvents(ctx context.Context, stream liveStreamer, sub string, since *int64) {
	ctx = store.WithSystemWork(ctx)
	replacedFrom := int64(-1)
	var subscription relaySubscription
	var subscribed bool
	defer func() {
		if subscribed {
			subscription.cancel()
		}
	}()
	readerCtx, epoch, err := s.socketViewContext(ctx, stream)
	if err != nil {
		s.endEventsAfterFailure(ctx, stream, sub, since, eventsEnd{reason: "could not resolve the socket's viewer", err: err})
		return
	}
	var head int64
	behind := -1
	for {
		next, err := s.eventRelay.subscribe(ctx, liveEventsBuffer)
		if err != nil {
			s.endEventsAfterFailure(ctx, stream, sub, since, eventsEnd{reason: "could not subscribe to the event stream relay", err: err})
			return
		}
		if subscribed {
			subscription.cancel()
		}
		subscription, subscribed = next, true
		var cursorAt *time.Time
		if head, cursorAt, behind, err = eventSubscriptionCheck(ctx, s.deps.Store.Pool, subscription.head, since); err != nil {
			s.endEventsAfterFailure(ctx, stream, sub, since, eventsEnd{reason: "could not read the event log's head", err: err})
			return
		}
		if !events.EventLogWasReset(subscription.head, subscription.headAt, head, cursorAt) {
			break
		}
		if since == nil && replacedFrom < 0 {
			if replacedFrom, err = s.eventLogUnbrokenThrough(ctx); err != nil {
				s.endEventsAfterFailure(ctx, stream, sub, since, eventsEnd{reason: "could not read the event log's unbroken ids", err: err})
				return
			}
		}
		subscription.wake()
		for open := true; open; {
			select {
			case <-ctx.Done():
				return
			case _, open = <-subscription.events:
			}
		}
	}

	replay, err := s.resolveEventReplay(readerCtx, since, subscription, head, replacedFrom, behind)
	if err != nil {
		through := subscription.head
		s.endEventsAfterFailure(ctx, stream, sub, since, eventsEnd{reason: "could not read the event log", err: err, through: &through, lag: replay.lag})
		return
	}
	if stream.SendWait(ctx, liveEventsStart(sub, replay.start, replay.complete)) != nil {
		return
	}
	delivery := socketEventDelivery{server: s, stream: stream, sub: sub, start: replay.start, ctx: readerCtx, epoch: epoch, ended: subscription.ended}
	if !delivery.sendPage(ctx, replay.start, replay.events) {
		return
	}

	after := replay.after
	for {
		select {
		case <-ctx.Done():
			return
		case <-delivery.epoch:
			if !delivery.refresh(ctx) {
				return
			}
			continue
		case event, open := <-subscription.events:
			if open {
				page := []relayedEvent{event}
			drain:
				for len(page) < liveEventsBuffer {
					select {
					case next, more := <-subscription.events:
						if !more {
							break drain
						}
						page = append(page, next)
					default:
						break drain
					}
				}
				for len(page) > 0 && page[0].Event.ID <= after {
					page = page[1:]
				}
				if len(page) == 0 {
					continue
				}
<<<<<<< 05a4f6ee
				if !delivery.sendPage(ctx, after, page) {
||||||| d853902591c6066fe414bd7f2036c97f2a665487
				if !delivery.send(ctx, event) {
=======
				if !delivery.sendPage(ctx, after, []relayedEvent{event}) {
>>>>>>> origin/legion/i19-e812
					return
				}
				after = page[len(page)-1].Event.ID
				continue
			}
		}
		select {
		case <-subscription.ended:
			endEventsBehind(ctx, stream, sub, after, eventsEnd{reason: "the event relay ended its run: the event log was reset, or the server is shutting down"})
			return
		default:
		}
		slog.Info("dispatch: the event relay dropped an events subscription that fell behind", "sub", sub, "after", after, "lag", replayLag{})
		if !delivery.refresh(ctx) {
			return
		}
		next, caughtUp, end := s.resumeEvents(delivery.ctx, subscription.ended, after)
		if end.reason != "" {
			endEventsBehind(ctx, stream, sub, after, end)
			return
		}
		subscription.cancel()
		subscription = next
		if !delivery.sendPage(ctx, after, caughtUp.events) {
			slog.Info("dispatch: an events subscription stopped before it queued its catch-up", "sub", sub, "after", after, "through", caughtUp.after, "lag", caughtUp.lag)
			return
		}
		slog.Info("dispatch: an events subscription caught up from the event log after a relay drop", "sub", sub, "after", after, "through", caughtUp.after, "lag", caughtUp.lag)
		after = caughtUp.after
	}
}

type socketEventDelivery struct {
	server *server
	stream liveStreamer
	sub    string
	start  int64
	ctx    context.Context
	epoch  <-chan struct{}
	ended  <-chan struct{}
}

<<<<<<< 05a4f6ee
func (d *socketEventDelivery) sendPage(ctx context.Context, after int64, events []relayedEvent) bool {
	for len(events) > 0 {
		if !d.refresh(ctx) {
||||||| d853902591c6066fe414bd7f2036c97f2a665487
func (d *socketEventDelivery) send(ctx context.Context, event relayedEvent) bool {
	if !d.refresh(ctx) {
		return false
	}
	return d.stream.SendWait(ctx, liveEventFrameAt(d.sub, event, d.epoch)) == nil
}

func (d *socketEventDelivery) sendPage(ctx context.Context, events []relayedEvent) bool {
	for _, event := range events {
		if !d.send(ctx, event) {
=======
func (d *socketEventDelivery) sendPage(ctx context.Context, after int64, events []relayedEvent) bool {
	var reader eventReader
	var readableMarks []int64
	var resolvedEpoch <-chan struct{}
	var resolved bool
	for index, event := range events {
		if !d.refresh(ctx) {
>>>>>>> origin/legion/i19-e812
			return false
		}
<<<<<<< 05a4f6ee
		epoch := d.epoch
		page := events[:min(len(events), maxEventPage)]
		visible, err := d.visiblePage(page)
		if err != nil {
			endEventsBehind(ctx, d.stream, d.sub, after, eventsEnd{reason: "could not read events under the receiving viewer", err: err})
			return false
		}
		if epochEnded(epoch) {
			continue
		}
		for _, event := range visible {
			if epochEnded(epoch) {
				break
			}
			if d.stream.SendWait(ctx, liveEventFrameAt(d.sub, event, epoch)) != nil {
				return false
			}
			after = event.Event.ID
		}
		if epochEnded(epoch) {
			for len(events) > 0 && events[0].Event.ID <= after {
				events = events[1:]
			}
			continue
		}
		after = page[len(page)-1].Event.ID
		events = events[len(page):]
||||||| d853902591c6066fe414bd7f2036c97f2a665487
=======
		visible, err := d.workflowRecordVisible(event.Event)
		if err != nil {
			endEventsBehind(ctx, d.stream, d.sub, after, eventsEnd{reason: "could not read the record event", err: err})
			return false
		}
		if !visible {
			after = event.Event.ID
			continue
		}
		mark, projected := event.Event.Type == agentMarkEvent, liveEventNeedsProjection(event.Event)
		if mark || projected {
			if !resolved || resolvedEpoch != d.epoch {
				viewer, err := d.eventViewer()
				if err != nil {
					endEventsBehind(ctx, d.stream, d.sub, after, eventsEnd{reason: "could not read the event viewer", err: err})
					return false
				}
				if !viewerSeesEveryRow(viewer) {
					var marks []int64
					for _, later := range events[index:] {
						if later.Event.Type == agentMarkEvent {
							marks = append(marks, later.Event.ID)
						}
					}
					if readableMarks, err = d.readableAgentMarks(viewer, marks); err != nil {
						endEventsBehind(ctx, d.stream, d.sub, after, eventsEnd{reason: "could not read which agent marks the viewer reads", err: err})
						return false
					}
				}
				reader, err = d.server.newEventReader(d.ctx, viewer, len(events), func(index int) model.Event { return events[index].Event })
				if err != nil {
					endEventsBehind(ctx, d.stream, d.sub, after, eventsEnd{reason: "could not read what the viewer knows of the events", err: err})
					return false
				}
				resolved, resolvedEpoch = true, d.epoch
			}
			if mark && !reader.everyRow {
				if _, readable := slices.BinarySearch(readableMarks, event.Event.ID); !readable {
					after = event.Event.ID
					continue
				}
			}
			if projected {
				changed, err := projectEventRelationships(&event.Event, reader)
				if err == nil && changed {
					event.Encoded, err = encodeLiveEvent(event.Event)
				}
				if err != nil {
					endEventsBehind(ctx, d.stream, d.sub, after, eventsEnd{reason: "could not project an event", err: err})
					return false
				}
			}
		}
		if d.stream.SendWait(ctx, liveEventFrameAt(d.sub, event, d.epoch)) != nil {
			return false
		}
		after = event.Event.ID
>>>>>>> origin/legion/i19-e812
	}
	return true
}

<<<<<<< 05a4f6ee
func (d *socketEventDelivery) visiblePage(page []relayedEvent) ([]relayedEvent, error) {
	viewer, held := socketContextViewer(d.ctx)
	if !held || viewerSeesEveryRow(viewer) {
		return page, nil
	}
	ids := make([]int64, len(page))
	for index := range page {
		ids[index] = page[index].Event.ID
	}
	ctx, cancel := d.server.socketReadContext(d.ctx)
	defer cancel()
	marks, arguments, err := d.server.ownMarksInSight(ctx, socketReaderActor(ctx), []any{ids})
	if err != nil {
		return nil, err
	}
	rows, err := d.server.readEventRows(ctx, model.Actor{}, eventSelect+`
		where e.id = any($1::bigint[])`+marks+` order by e.id asc
	`, arguments...)
	if err != nil {
		return nil, err
	}
	visible := make([]relayedEvent, 0, len(rows))
	index := 0
	for _, event := range rows {
		for index < len(page) && page[index].Event.ID < event.ID {
			index++
		}
		if index == len(page) || page[index].Event.ID != event.ID || !page[index].Event.CreatedAt.Equal(event.CreatedAt) {
			return nil, errSocketEventLogChanged
		}
		encoded, err := encodeLiveEvent(event)
		if err != nil {
			return nil, err
		}
		visible = append(visible, relayedEvent{Event: event, Encoded: encoded})
	}
	return visible, nil
}

||||||| d853902591c6066fe414bd7f2036c97f2a665487
=======
// liveEventNeedsProjection reports whether the event can name what a reader may not see. An event
// that cannot goes out without a read of its reader, which every socket would make for itself.
func liveEventNeedsProjection(event model.Event) bool {
	if contracts.IsDispatchChildEvent(event.Type) || contracts.ProjectableDispatchEvent(event.Type).Needed() ||
		projectOwnEvents[event.Type] || followerEvents[event.Type] || event.Actor.Kind == "session" {
		return true
	}
	payload, ok := event.Payload.(json.RawMessage)
	return !ok || contracts.MayNameDispatchSession(payload) || bytes.Contains(payload, askSessionsMember) || bytes.Contains(payload, referencesChangedMember)
}

func (d *socketEventDelivery) readableAgentMarks(viewer model.Viewer, marks []int64) ([]int64, error) {
	if len(marks) == 0 {
		return nil, nil
	}
	ctx := store.WithViewerSource(withHeldViewer(d.ctx, viewer), d.server.storeViewer)
	rows, err := d.server.deps.Store.Pool.Query(ctx, `
		select id, coalesce(payload->>'login' = nullif($2::text, ''), false), coalesce(payload->>'session_id', '')
		from events where id = any($1::bigint[]) order by id
	`, marks, viewer.Person)
	if err != nil {
		return nil, fmt.Errorf("read the viewer's agent marks: %w", err)
	}
	type agentMark struct {
		ID      int64
		Own     bool
		Session string
	}
	served, err := pgx.CollectRows(rows, pgx.RowToStructByPos[agentMark])
	if err != nil {
		return nil, fmt.Errorf("read the viewer's agent marks: %w", err)
	}
	reader, _ := model.SocketReader(d.ctx)
	if !reader.Credential.Holds(model.ScopePerson) {
		var own []string
		for _, mark := range served {
			if mark.Own {
				own = append(own, mark.Session)
			}
		}
		seen, err := d.server.projectVisibleSessions(ctx, own, viewer)
		if err != nil {
			return nil, err
		}
		served = slices.DeleteFunc(served, func(mark agentMark) bool { return mark.Own && !seen[mark.Session] })
	}
	readable := make([]int64, len(served))
	for index, mark := range served {
		readable[index] = mark.ID
	}
	return readable, nil
}

func (d *socketEventDelivery) workflowRecordVisible(event model.Event) (bool, error) {
	if event.Type != model.StepRecordedEventType && event.Type != model.PlanRecordedEventType {
		return true, nil
	}
	caller, socket := model.SocketReader(d.ctx)
	if !socket {
		if viewer, held := viewerFrom(d.ctx); held && viewer.All {
			return true, nil
		}
		request, ok := d.ctx.Value(requestViewerKey{}).(*lazyViewer)
		if !ok {
			return false, nil
		}
		caller = request.caller
	}
	credential, err := access.CredentialArgument(caller)
	if err != nil {
		return false, err
	}
	var visible bool
	err = d.server.deps.Store.Pool.QueryRow(d.ctx, workflowRecordVisibilitySQL("$3")+`select `+workflowRecordVisibleSQL+`
		from events e left join issues i on i.key = e.issue_key
		where e.id = $1 and e.created_at = $2
	`, event.ID, event.CreatedAt, credential).Scan(&visible)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, errSocketEventLogChanged
	}
	return visible, err
}

func (d *socketEventDelivery) eventViewer() (model.Viewer, error) {
	viewer, held := viewerFrom(d.ctx)
	caller, socket := model.SocketReader(d.ctx)
	if socket {
		if caller.Viewer != nil {
			viewer, held = *caller.Viewer, true
		}
	} else if request, ok := d.ctx.Value(requestViewerKey{}).(*lazyViewer); ok {
		caller = request.caller
	}
	if !held {
		return *model.ServerViewer, nil
	}
	if viewer.All || caller.Credential == nil {
		return viewer, nil
	}
	return d.server.viewerOf(d.ctx, caller)
}

>>>>>>> origin/legion/i19-e812
func (d *socketEventDelivery) refresh(ctx context.Context) bool {
	for {
		select {
		case <-d.epoch:
		default:
			return true
		}
		progress, ok := flushEventWrites(ctx, d.stream)
		if !ok {
			return false
		}
		after := max(progress.written, d.start)
		select {
		case <-d.ended:
			endEventsBehind(ctx, d.stream, d.sub, after, eventsEnd{reason: "the event relay ended before the access-change catch-up"})
			return false
		default:
		}
		var err error
		d.ctx, d.epoch, err = d.server.socketViewContext(ctx, d.stream)
		if err != nil {
			endEventsBehind(ctx, d.stream, d.sub, after, eventsEnd{reason: "could not resolve the socket's viewer", err: err})
			return false
		}
		if len(progress.dropped) == 0 {
			continue
		}
		recovered, err := d.rereadDiscarded(after, progress.dropped)
		if err != nil {
			endEventsBehind(ctx, d.stream, d.sub, after, eventsEnd{reason: "could not recover events discarded on access change", err: err})
			return false
		}
<<<<<<< 05a4f6ee
		for _, frame := range recovered {
||||||| d853902591c6066fe414bd7f2036c97f2a665487
		for _, frame := range progress.dropped {
			frame.epoch = d.epoch
=======
		for _, frame := range recovered {
			frame.epoch = d.epoch
>>>>>>> origin/legion/i19-e812
			if d.stream.SendWait(ctx, frame) != nil {
				return false
			}
		}
	}
}

func (d *socketEventDelivery) rereadDiscarded(after int64, frames []queuedLiveEvent) ([]queuedLiveEvent, error) {
	last := frames[len(frames)-1]
<<<<<<< 05a4f6ee
	ids := make([]int64, len(frames))
	for index := range frames {
		ids[index] = frames[index].position
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	rows, err := d.server.readEventRows(d.ctx, model.Actor{}, eventSelect+`
		where e.id > $1 and e.id <= $2
		  and exists (select 1 from events c where c.id = $2 and c.created_at = $3)
		order by e.id asc limit $4
	`, after, last.position, last.createdAt, len(frames)+1)
	if err != nil {
		return err
=======
	ids := make([]int64, len(frames))
	for i, frame := range frames {
		ids[i] = frame.position
	}
	rows, err := d.server.readEventRows(withHeldViewer(d.ctx, *model.ServerViewer), model.Actor{}, eventSelect+`
		where e.id > $1 and e.id <= $2
		  and exists (select 1 from events c where c.id = $2 and c.created_at = $3)
		  and e.id = any($4)
		order by e.id asc
	`, after, last.position, last.createdAt, ids)
	if err != nil {
		return nil, err
>>>>>>> origin/legion/i19-e812
	}
<<<<<<< 05a4f6ee
	ctx, cancel := d.server.socketReadContext(d.ctx)
	defer cancel()
	viewer, held := socketContextViewer(ctx)
	scoped := held && !viewerSeesEveryRow(viewer)
	var rows []model.Event
	var err error
	if scoped {
		var unchanged bool
		if err := d.server.deps.Store.Pool.QueryRow(systemLogRead(ctx), `
			select exists (select 1 from events c where c.id = $1 and c.created_at = $2)
		`, last.position, last.createdAt).Scan(&unchanged); err != nil {
			return nil, err
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	if len(rows) != len(frames) {
		return errSocketEventLogChanged
	}
	for i, event := range rows {
		if event.ID != frames[i].position || !event.CreatedAt.Equal(frames[i].createdAt) {
			return errSocketEventLogChanged
=======
	if len(rows) != len(frames) {
		return nil, errSocketEventLogChanged
	}
	var marks []int64
	for i, event := range rows {
		if event.ID != frames[i].position || !event.CreatedAt.Equal(frames[i].createdAt) {
			return nil, errSocketEventLogChanged
		}
		if event.Type == agentMarkEvent {
			marks = append(marks, event.ID)
>>>>>>> origin/legion/i19-e812
		}
		if !unchanged {
			return nil, errSocketEventLogChanged
		}
		marks, arguments, err := d.server.ownMarksInSight(ctx, socketReaderActor(ctx), []any{ids})
		if err != nil {
			return nil, err
		}
		rows, err = d.server.readEventRows(ctx, model.Actor{}, eventSelect+`
			where e.id = any($1::bigint[])`+marks+` order by e.id asc
		`, arguments...)
		if err != nil {
			return nil, err
		}
	} else {
		rows, err = d.server.readEventRows(systemLogRead(withHeldViewer(ctx, *model.ServerViewer)), model.Actor{}, eventSelect+`
			where e.id > $1 and e.id <= $2
			  and exists (select 1 from events c where c.id = $2 and c.created_at = $3)
			  and e.id = any($4::bigint[])
			order by e.id asc
		`, after, last.position, last.createdAt, ids)
	}
<<<<<<< 05a4f6ee
	if err != nil {
		return nil, err
	}
	if !scoped && len(rows) != len(frames) {
		return nil, errSocketEventLogChanged
	}
	recovered := make([]queuedLiveEvent, 0, len(rows))
	index := 0
	for _, event := range rows {
		for index < len(frames) && frames[index].position < event.ID {
			index++
		}
		if index == len(frames) || event.ID != frames[index].position || !event.CreatedAt.Equal(frames[index].createdAt) {
			return nil, errSocketEventLogChanged
		}
		encoded, err := encodeLiveEvent(event)
		if err != nil {
			return nil, err
		}
		recovered = append(recovered, liveEventFrameAt(d.sub, relayedEvent{Event: event, Encoded: encoded}, d.epoch))
	}
	return recovered, nil
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	return nil
=======
	var reader eventReader
	var readableMarks []int64
	var resolved bool
	recovered := frames[:0]
	for i, event := range rows {
		visible, err := d.workflowRecordVisible(event)
		if err != nil {
			return nil, err
		}
		if !visible {
			continue
		}
		mark, projected := event.Type == agentMarkEvent, liveEventNeedsProjection(event)
		if !mark && !projected {
			recovered = append(recovered, frames[i])
			continue
		}
		if !resolved {
			viewer, err := d.eventViewer()
			if err != nil {
				return nil, err
			}
			if !viewerSeesEveryRow(viewer) {
				if readableMarks, err = d.readableAgentMarks(viewer, marks); err != nil {
					return nil, err
				}
			}
			reader, err = d.server.newEventReader(d.ctx, viewer, len(rows), func(index int) model.Event { return rows[index] })
			if err != nil {
				return nil, err
			}
			resolved = true
		}
		if mark && !reader.everyRow {
			if _, readable := slices.BinarySearch(readableMarks, event.ID); !readable {
				continue
			}
		}
		if projected {
			if _, err := projectEventRelationships(&event, reader); err != nil {
				return nil, err
			}
			frames[i].wire.Event, err = encodeLiveEvent(event)
			if err != nil {
				return nil, err
			}
		}
		recovered = append(recovered, frames[i])
	}
	return recovered, nil
>>>>>>> origin/legion/i19-e812
}

var errSocketEventLogChanged = errors.New("the event log changed while recovering socket frames")

type eventReplay struct {
	events   []relayedEvent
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

func (s *server) resolveEventReplay(ctx context.Context, since *int64, subscription relaySubscription, head, replacedFrom int64, behind int) (eventReplay, error) {
	published := subscription.head
	if since == nil {
		if replacedFrom < 0 {
			return eventReplay{start: published, after: published}, nil
		}
		return s.replayThrough(ctx, min(replacedFrom, published), published, subscription.headAt, false, -1)
	}
	resume := *since
	if resume > published {
		if resume <= head {
			return eventReplay{complete: true, start: resume, after: resume, lag: replayLag{events: lagExactly(0), bytes: lagExactly(0)}}, nil
		}
		return eventReplay{start: published, after: published}, nil
	}
	return s.replayThrough(ctx, resume, published, subscription.headAt, true, behind)
}

func (s *server) replayThrough(ctx context.Context, from, published int64, publishedAt time.Time, complete bool, behind int) (eventReplay, error) {
	if behind < 0 {
		if err := s.deps.Store.Pool.QueryRow(systemLogRead(ctx), `
			select count(*) from (select 1 from events where id > $1 and id <= $2 order by id limit $3) as behind
		`, from, published, maxLiveReplay+1).Scan(&behind); err != nil {
			return eventReplay{}, err
		}
	}
	if behind > maxLiveReplay {
		return eventReplay{start: published, after: published, lag: replayLag{events: lagAtLeast(behind)}}, nil
	}
	lag := replayLag{events: lagExactly(behind)}
<<<<<<< 05a4f6ee
	missed, err := s.readEventRows(systemLogRead(withHeldViewer(ctx, *model.ServerViewer)), model.Actor{}, eventSelect+`
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	missed, err := s.readEventRows(ctx, model.Actor{}, eventSelect+`
=======
	missed, err := s.readEventRows(withHeldViewer(ctx, *model.ServerViewer), model.Actor{}, eventSelect+`
>>>>>>> origin/legion/i19-e812
		where e.id > $1 and e.id <= $2
		  and exists (select 1 from events c where c.id = $2 and c.created_at = $3)
		order by e.id asc limit $4
	`, from, published, publishedAt, maxLiveReplay)
	if err != nil {
		return eventReplay{lag: lag}, err
	}
	if len(missed) != behind {
		return eventReplay{lag: lag}, errSocketEventLogChanged
	}
	replayed := make([]relayedEvent, 0, len(missed))
	size := 0
	for _, event := range missed {
		encoded, err := encodeLiveEvent(event)
		if err != nil {
			return eventReplay{lag: lag}, err
		}
		size += len(encoded)
		if size > maxLiveReplayBytes {
			lag.bytes = lagAtLeast(size)
			return eventReplay{start: published, after: published, lag: lag}, nil
		}
		replayed = append(replayed, relayedEvent{Event: event, Encoded: encoded})
	}
	lag.bytes = lagExactly(size)
	return eventReplay{events: replayed, complete: complete, start: from, after: published, lag: lag}, nil
}

func (s *server) resumeEvents(ctx context.Context, previous <-chan struct{}, after int64) (relaySubscription, eventReplay, eventsEnd) {
	next, err := s.eventRelay.subscribe(systemLogRead(ctx), liveEventsBuffer)
	if err != nil {
		return relaySubscription{}, eventReplay{}, eventsEnd{reason: "could not subscribe to the event stream relay", err: err}
	}
	if next.ended != previous {
		next.cancel()
		return relaySubscription{}, eventReplay{}, eventsEnd{reason: "the event relay ended during catch-up"}
	}
	head, cursorAt, behind, err := eventSubscriptionCheck(systemLogRead(ctx), s.deps.Store.Pool, next.head, &after)
	var end eventsEnd
	switch {
	case err != nil:
		end = eventsEnd{reason: "could not read the event log's head", err: err}
	case events.EventLogWasReset(next.head, next.headAt, head, cursorAt):
		end = eventsEnd{reason: "the event log was reset"}
	default:
		caughtUp, err := s.resolveEventReplay(ctx, &after, next, head, -1, behind)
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
	through := next.head
	end.through = &through
	next.cancel()
	return relaySubscription{}, eventReplay{}, end
}

func eventSubscriptionCheck(ctx context.Context, q queryer, cursor int64, since *int64) (maxID int64, cursorAt *time.Time, behind int, err error) {
	if err := q.QueryRow(ctx, `
		select coalesce((select max(id) from events), 0), (select created_at from events where id = $1),
			case when $2::bigint is null or $2::bigint > $1 then -1
			else (select count(*) from (select 1 from events where id > $2::bigint and id <= $1 order by id limit $3) as b)::int end
	`, cursor, since, maxLiveReplay+1).Scan(&maxID, &cursorAt, &behind); err != nil {
		return 0, nil, 0, err
	}
	return maxID, cursorAt, behind, nil
}

func (s *server) endEventsAfterFailure(ctx context.Context, stream liveStreamer, sub string, since *int64, end eventsEnd) {
	if ctx.Err() != nil {
		return
	}
	s.log().Warn("dispatch: an events subscription "+end.reason+"; it ends, and its page subscribes again", "error", end.err)
	if s.clock().Sleep(ctx, eventRelayRetry) != nil {
		return
	}
	after := int64(-1)
	if since != nil {
		after = *since
	}
	endEventsBehind(ctx, stream, sub, after, end)
}

type eventsEnd struct {
	reason  string
	err     error
	through *int64
	lag     replayLag
}

func endEventsBehind(ctx context.Context, stream liveStreamer, sub string, after int64, end eventsEnd) {
	queued := stream.SendWait(ctx, liveEnded(sub, liveEndedBehind)) == nil
	attrs := []any{"sub", sub, "reason", end.reason}
	if after >= 0 {
		attrs = append(attrs, "after", after)
	}
	if end.through != nil {
		attrs = append(attrs, "through", *end.through)
	}
	attrs = append(attrs, "lag", end.lag, "queued", queued)
	if end.err != nil {
		slog.Warn("dispatch: an events subscription ended as behind", append(attrs, "error", end.err)...)
		return
	}
	slog.Info("dispatch: an events subscription ended as behind", attrs...)
}

func liveEventsStart(sub string, since int64, replayComplete bool) LiveEventsStart {
	return LiveEventsStart{Type: "events_start", Sub: sub, Since: strconv.FormatInt(since, 10), ReplayComplete: replayComplete}
}

func liveEventFrame(sub string, event relayedEvent) LiveEventFrame {
	return LiveEventFrame{
		Type: "event", Sub: sub, ID: strconv.FormatInt(event.Event.ID, 10), Event: event.Encoded,
	}
}

type queuedLiveEvent struct {
	wire      LiveEventFrame
	epoch     <-chan struct{}
	position  int64
	createdAt time.Time
}

func liveEventFrameAt(sub string, event relayedEvent, epoch <-chan struct{}) queuedLiveEvent {
	return queuedLiveEvent{
		wire:      liveEventFrame(sub, event),
		epoch:     epoch,
		position:  event.Event.ID,
		createdAt: event.Event.CreatedAt,
	}
}

func encodeLiveEvent(event model.Event) ([]byte, error) {
	payload, err := eventAnswerPayload(event)
	if err != nil {
		return nil, err
	}
	event.Payload = payload
	event.Trees = eventDisplayTrees(event)
	return json.Marshal(event)
}
