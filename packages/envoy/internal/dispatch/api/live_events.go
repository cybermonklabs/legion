package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"time"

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
	viewer, _ := socketContextViewer(readerCtx)
	if replay.viewer != nil {
		viewer = *replay.viewer
	}
	if since != nil && replay.complete {
		lost, err := s.lostProjectBeforeResume(ctx, stream, viewer, *since)
		if err != nil {
			s.endEventsAfterFailure(ctx, stream, sub, since, eventsEnd{reason: "could not read whether the reader lost a project", err: err, lag: replay.lag})
			return
		}
		replay.complete = !lost
	}
	if stream.SendWait(ctx, liveEventsStart(sub, replay.start, replay.complete)) != nil {
		return
	}
	delivery := socketEventDelivery{
		server: s, stream: stream, sub: sub, start: replay.start, ctx: readerCtx, viewer: viewer, epoch: epoch, ended: subscription.ended,
	}
	if !delivery.sendPage(ctx, replay.start, replay.events, replay.scoped) {
		return
	}

	after := replay.after
	for {
		select {
		case <-ctx.Done():
			return
		case <-delivery.epoch:
			if !delivery.refresh(ctx, after) {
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
				if !delivery.sendPage(ctx, after, page, false) {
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
		if !delivery.refresh(ctx, after) {
			return
		}
		next, caughtUp, end := s.resumeEvents(delivery.ctx, subscription.ended, after)
		if end.reason != "" {
			endEventsBehind(ctx, stream, sub, after, end)
			return
		}
		subscription.cancel()
		subscription = next
		if caughtUp.viewer != nil {
			if err := delivery.follow(ctx, *caughtUp.viewer, after); err != nil {
				delivery.endBehind(ctx, after, eventsEnd{reason: "could not read whether the reader lost a project", err: err})
				return
			}
		}
		if !delivery.sendPage(ctx, after, caughtUp.events, caughtUp.scoped) {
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
	viewer model.Viewer
	epoch  <-chan struct{}
	ended  <-chan struct{}
}

// scoped says that the caller read events for this reader under d.epoch, so they need no second read while it lasts.
func (d *socketEventDelivery) sendPage(ctx context.Context, after int64, events []relayedEvent, scoped bool) bool {
	readIn := d.epoch
	for len(events) > 0 {
		if !d.refresh(ctx, after) {
			return false
		}
		epoch := d.epoch
		page := events[:min(len(events), maxEventPage)]
		visible := page
		if !scoped || epoch != readIn {
			var err error
			if visible, err = d.visiblePage(page, after); err != nil {
				d.endBehind(ctx, after, eventsEnd{reason: "could not read events under the receiving viewer", err: err})
				return false
			}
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
	}
	return true
}

func (d *socketEventDelivery) visiblePage(page []relayedEvent, after int64) ([]relayedEvent, error) {
	pageRestricted := false
	for _, event := range page {
		if event.Restricted {
			pageRestricted = true
			break
		}
	}
	viewer, held := socketContextViewer(d.ctx)
	if !held {
		return nil, errNoRequestViewer
	}
	readCtx := d.ctx
	if pageRestricted || !viewerSeesEveryRow(viewer) {
		if reader, ok := model.SocketReader(d.ctx); ok {
			fresh, err := d.server.resolveSocketViewer(d.ctx, reader)
			if err != nil {
				return nil, err
			}
			if err := d.follow(d.ctx, fresh, after); err != nil {
				return nil, err
			}
			viewer = fresh
			reader.Viewer = &fresh
			readCtx = socketReaderContext(d.ctx, reader)
		}
	}
	if viewerSeesEveryRow(viewer) {
		return page, nil
	}
	ids := make([]int64, len(page))
	for index := range page {
		ids[index] = page[index].Event.ID
	}
	ctx, cancel := d.server.socketReadContext(readCtx)
	defer cancel()
	selection, seen, arguments, err := d.server.eventsInSight(ctx, socketReaderActor(ctx), []any{ids})
	if err != nil {
		return nil, err
	}
	rows, err := d.server.readEventRows(ctx, model.Actor{}, selection+`
		where e.id = any($1::bigint[]) and `+seen+` order by e.id asc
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

func (d *socketEventDelivery) refresh(ctx context.Context, sent int64) bool {
	asked := false
	for {
		select {
		case <-d.epoch:
		default:
			if asked || !d.keepsOlderViewer() {
				return true
			}
			current, epoch, err := d.server.socketViewContext(ctx, d.stream)
			if err != nil {
				endEventsBehind(ctx, d.stream, d.sub, sent, eventsEnd{reason: "could not resolve the socket's viewer", err: err})
				return false
			}
			// Another epoch means that d.epoch has ended, so the frames dropped for it are still to be read again.
			if epoch == d.epoch {
				d.ctx, asked = current, true
				if !d.followContext(ctx, sent) {
					return false
				}
			}
			continue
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
		if !d.followContext(ctx, after) {
			return false
		}
		asked = true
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

func (d *socketEventDelivery) keepsOlderViewer() bool {
	stream, ok := d.stream.(*liveSubscriptionStream)
	return ok && !stream.socket.viewerReadIn(d.epoch)
}

func (d *socketEventDelivery) rereadDiscarded(after int64, frames []queuedLiveEvent) ([]queuedLiveEvent, error) {
	last := frames[len(frames)-1]
	ids := make([]int64, len(frames))
	for index := range frames {
		ids[index] = frames[index].position
	}
	ctx, cancel := d.server.socketReadContext(d.ctx)
	defer cancel()
	viewer, held := socketContextViewer(ctx)
	if !held {
		return nil, errNoRequestViewer
	}
	scoped := !viewerSeesEveryRow(viewer)
	var rows []model.Event
	var err error
	if scoped {
		var unchanged bool
		if err := d.server.deps.Store.Pool.QueryRow(systemLogRead(ctx), `
			select exists (select 1 from events c where c.id = $1 and c.created_at = $2)
		`, last.position, last.createdAt).Scan(&unchanged); err != nil {
			return nil, err
		}
		if !unchanged {
			return nil, errSocketEventLogChanged
		}
		var selection, seen string
		arguments := []any{ids}
		if selection, seen, arguments, err = d.server.eventsInSight(ctx, socketReaderActor(ctx), arguments); err != nil {
			return nil, err
		}
		rows, err = d.server.readEventRows(ctx, model.Actor{}, selection+`
			where e.id = any($1::bigint[]) and `+seen+` order by e.id asc
		`, arguments...)
	} else {
		rows, err = d.server.readEventRows(systemLogRead(withHeldViewer(ctx, *model.ServerViewer)), model.Actor{}, eventSelect+`
			where e.id > $1 and e.id <= $2
			  and exists (select 1 from events c where c.id = $2 and c.created_at = $3)
			  and e.id = any($4::bigint[])
			order by e.id asc
		`, after, last.position, last.createdAt, ids)
	}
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
}

var errSocketEventLogChanged = errors.New("the event log changed while recovering socket frames")

type eventReplay struct {
	events   []relayedEvent
	viewer   *model.Viewer
	scoped   bool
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
	viewer, held := socketContextViewer(ctx)
	if !held {
		return eventReplay{lag: lag}, errNoRequestViewer
	}
	if !viewerSeesEveryRow(viewer) {
		return s.scopedReplayThrough(ctx, from, published, publishedAt, complete, behind, lag)
	}
	missed, restricted, err := s.readEventRowsWithRestriction(systemLogRead(withHeldViewer(ctx, *model.ServerViewer)), model.Actor{}, eventRestrictedSelect+`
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
	if len(missed) > 0 {
		s.eventRelay.noteRestricted(restricted)
		if restricted {
			if reader, ok := model.SocketReader(ctx); ok {
				fresh, err := s.resolveSocketViewer(ctx, reader)
				if err != nil {
					return eventReplay{lag: lag}, err
				}
				if !viewerSeesEveryRow(fresh) {
					reader.Viewer = &fresh
					return s.scopedReplayThrough(socketReaderContext(ctx, reader), from, published, publishedAt, complete, behind, lag)
				}
			}
		}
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
		replayed = append(replayed, relayedEvent{Event: event, Encoded: encoded, Restricted: restricted})
	}
	lag.bytes = lagExactly(size)
	return eventReplay{events: replayed, complete: complete, start: from, after: published, lag: lag}, nil
}

func (s *server) scopedReplayThrough(ctx context.Context, from, published int64, publishedAt time.Time, complete bool, behind int, lag replayLag) (eventReplay, error) {
	if behind == 0 {
		lag.bytes = lagExactly(0)
		return eventReplay{complete: complete, start: from, after: published, lag: lag}, nil
	}
	readCtx := ctx
	var viewer *model.Viewer
	if reader, ok := model.SocketReader(ctx); ok {
		fresh, err := s.resolveSocketViewer(ctx, reader)
		if err != nil {
			return eventReplay{lag: lag}, err
		}
		viewer, reader.Viewer = &fresh, &fresh
		readCtx = socketReaderContext(ctx, reader)
	}
	selection, seen, arguments, err := s.eventsInSight(readCtx, socketReaderActor(readCtx), []any{from, published, maxLiveReplay})
	if err != nil {
		return eventReplay{lag: lag}, err
	}
	missed, err := s.readEventRows(readCtx, model.Actor{}, selection+`
		where e.id > $1 and e.id <= $2 and `+seen+`
		order by e.id asc limit $3
	`, arguments...)
	if err != nil {
		return eventReplay{lag: lag}, err
	}
	var unchanged bool
	if err := s.deps.Store.Pool.QueryRow(systemLogRead(ctx), `
		select exists (select 1 from events c where c.id = $1 and c.created_at = $2)
		  and (select count(*) from (select 1 from events where id > $3 and id <= $1 order by id limit $4) as b) = $5
	`, published, publishedAt, from, maxLiveReplay+1, behind).Scan(&unchanged); err != nil {
		return eventReplay{lag: lag}, err
	}
	if !unchanged {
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
			return eventReplay{viewer: viewer, start: published, after: published, lag: lag}, nil
		}
		replayed = append(replayed, relayedEvent{Event: event, Encoded: encoded, Restricted: true})
	}
	lag.bytes = lagExactly(size)
	return eventReplay{events: replayed, viewer: viewer, scoped: true, complete: complete, start: from, after: published, lag: lag}, nil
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
	event.Trees = eventDisplayTrees(event)
	return json.Marshal(event)
}
