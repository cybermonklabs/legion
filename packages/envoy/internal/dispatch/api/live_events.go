package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
				// One read answers for a whole page, so a burst costs a limited reader one page.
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
				if !delivery.sendPage(ctx, after, page) {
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

func (d *socketEventDelivery) sendPage(ctx context.Context, after int64, events []relayedEvent) bool {
	for len(events) > 0 {
		if !d.refresh(ctx) {
			return false
		}
		page := events[:min(len(events), maxEventPage)]
		if slices.ContainsFunc(page, d.missesNewProject) {
			d.server.socketAccess.Invalidate()
			if !d.refresh(ctx) {
				return false
			}
		}
		epoch := d.epoch
		visible, err := d.visiblePage(page)
		if err != nil {
			endEventsBehind(ctx, d.stream, d.sub, after, eventsEnd{reason: "could not read events under the receiving viewer", err: err})
			return false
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
	}
	return true
}

// missesNewProject reports whether event makes a project that the socket's open viewer lacks. The build of the release
// before gives no notice of a new project, and nothing else renews an open viewer.
func (d *socketEventDelivery) missesNewProject(event relayedEvent) bool {
	reader, socket := model.SocketReader(d.ctx)
	return socket && event.Event.Type == "project.created" && reader.Viewer != nil &&
		access.SeesEveryRow(*reader.Viewer) && !slices.Contains(reader.Viewer.Sees, event.Event.Project)
}

// visiblePage answers the events of page that the socket's reader sees, each as that reader may
// know it. The relay reads the log once for every socket, as the server, so a reader from whom a
// row can be hidden has the page read again under their own viewer.
func (d *socketEventDelivery) visiblePage(page []relayedEvent) ([]relayedEvent, error) {
	reader, err := d.pageReader(page)
	if err != nil {
		return nil, err
	}
	if access.SeesEveryRow(*reader.Viewer) {
		return d.withoutHiddenRecords(page)
	}
	ids := make([]int64, len(page))
	for index := range page {
		ids[index] = page[index].Event.ID
	}
	ctx, cancel := d.server.socketReadContext(socketReaderContext(d.ctx, reader))
	defer cancel()
	rows, err := d.server.readableEvents(ctx, reader, ids)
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

func liveEventNeedsProjection(event model.Event) bool {
	if contracts.IsDispatchChildEvent(event.Type) || contracts.ProjectableDispatchEvent(event.Type).Needed() ||
		projectOwnEvents[event.Type] || followerEvents[event.Type] || event.Type == model.CheckStateChangedEventType ||
		event.Actor.Kind == "session" || event.Actor.Act != nil {
		return true
	}
	payload, ok := event.Payload.(json.RawMessage)
	return !ok || contracts.MayNameDispatchSession(payload) || bytes.Contains(payload, askSessionsMember) || bytes.Contains(payload, referencesChangedPrefix)
}

// judgedByItsRow reports whether the row policy alone decides who reads an event of kind, by a row that its payload names.
func judgedByItsRow(kind string) bool {
	return kind == agentMarkEvent || kind == model.RoleUndeliveredEventType || contracts.IsDispatchResultEvent(kind)
}

// pageReader answers the socket's reader with what they see now. The epoch's own viewer serves a
// reader who saw every row, for a page that names nothing a reader may not see. Creating a project
// ends no access epoch, so for any other reader that viewer would withhold the events of a new
// public project from an open page.
func (d *socketEventDelivery) pageReader(page []relayedEvent) (model.Actor, error) {
	caller, socket := model.SocketReader(d.ctx)
	if !socket {
		if request, ok := d.ctx.Value(requestViewerKey{}).(*lazyViewer); ok {
			caller = request.caller
		}
	}
	var viewer model.Viewer
	switch {
	case socket && caller.Viewer != nil:
		viewer = *caller.Viewer
	case caller.Credential == nil:
		viewer = viewerFrom(d.ctx)
	}
	if caller.Credential != nil && !viewer.All && (!access.SeesEveryRow(viewer) ||
		slices.ContainsFunc(page, func(event relayedEvent) bool {
			return judgedByItsRow(event.Event.Type) || liveEventNeedsProjection(event.Event)
		})) {
		var err error
		if viewer, err = d.server.eventReaderViewer(d.ctx, caller); err != nil {
			return model.Actor{}, err
		}
	}
	caller.Viewer = &viewer
	return caller, nil
}

// readableEvents reads those of the events ids that ctx's reader sees, under the conditions of the
// pages of the event log (readEventsAfterID).
func (s *server) readableEvents(ctx context.Context, reader model.Actor, ids []int64) ([]model.Event, error) {
	marks, arguments, err := s.ownMarksInSight(ctx, reader, []any{ids})
	if err != nil {
		return nil, err
	}
	prefix, records, arguments, err := eventLogRecordVisibility(ctx, reader, arguments)
	if err != nil {
		return nil, err
	}
	return s.readEventRows(ctx, reader, prefix+eventSelect+`
		where e.id = any($1::bigint[]) and `+eventPeopleKnown+marks+records+`
		order by e.id asc
	`, arguments...)
}

// withoutHiddenRecords leaves out of page the steps and plans whose issue is gone, or is not the
// credential's to read, which no viewer's own sight decides.
func (d *socketEventDelivery) withoutHiddenRecords(page []relayedEvent) ([]relayedEvent, error) {
	if !slices.ContainsFunc(page, func(event relayedEvent) bool { return isWorkflowRecord(event.Event) }) {
		return page, nil
	}
	visible := make([]relayedEvent, 0, len(page))
	for _, event := range page {
		shown, err := d.workflowRecordVisible(event.Event)
		if err != nil {
			return nil, err
		}
		if shown {
			visible = append(visible, event)
		}
	}
	return visible, nil
}

func isWorkflowRecord(event model.Event) bool {
	return slices.Contains(model.RecordEventTypes, event.Type)
}

func (d *socketEventDelivery) workflowRecordVisible(event model.Event) (bool, error) {
	if !isWorkflowRecord(event) {
		return true, nil
	}
	caller, socket := model.SocketReader(d.ctx)
	if !socket {
		if viewerFrom(d.ctx).All {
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
	err = d.server.deps.Store.Pool.QueryRow(systemLogRead(d.ctx), workflowRecordVisibilitySQL(access.ResolveArgumentSQL("$3"))+`select `+workflowRecordVisibleSQL+`
		from events e left join issues i on i.key = e.issue_key
		where e.id = $1 and e.created_at = $2
	`, event.ID, event.CreatedAt, credential).Scan(&visible)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, errSocketEventLogChanged
	}
	return visible, err
}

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
		for _, frame := range recovered {
			if d.stream.SendWait(ctx, frame) != nil {
				return false
			}
		}
	}
}

func (d *socketEventDelivery) rereadDiscarded(after int64, frames []queuedLiveEvent) ([]queuedLiveEvent, error) {
	last := frames[len(frames)-1]
	ids := make([]int64, len(frames))
	for i, frame := range frames {
		ids[i] = frame.position
	}
	rows, err := d.server.readEventRows(systemLogRead(asServer(d.ctx)), model.Actor{}, eventSelect+`
		where e.id > $1 and e.id <= $2
		  and exists (select 1 from events c where c.id = $2 and c.created_at = $3)
		  and e.id = any($4)
		order by e.id asc
	`, after, last.position, last.createdAt, ids)
	if err != nil {
		return nil, err
	}
	if len(rows) != len(frames) {
		return nil, errSocketEventLogChanged
	}
	dropped := make([]relayedEvent, len(rows))
	for i, event := range rows {
		if event.ID != frames[i].position || !event.CreatedAt.Equal(frames[i].createdAt) {
			return nil, errSocketEventLogChanged
		}
		encoded, err := encodeLiveEvent(event)
		if err != nil {
			return nil, err
		}
		dropped[i] = relayedEvent{Event: event, Encoded: encoded}
	}
	visible, err := d.visiblePage(dropped)
	if err != nil {
		return nil, err
	}
	recovered := make([]queuedLiveEvent, len(visible))
	for i, event := range visible {
		recovered[i] = liveEventFrameAt(d.sub, event, d.epoch)
	}
	return recovered, nil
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
	missed, err := s.readEventRows(systemLogRead(asServer(ctx)), model.Actor{}, eventSelect+`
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
