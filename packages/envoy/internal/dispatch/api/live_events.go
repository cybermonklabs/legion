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
	if !delivery.sendPage(ctx, replay.events) {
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
				if event.Event.ID <= after {
					continue
				}
				if !delivery.send(ctx, event) {
					return
				}
				after = event.Event.ID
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
		if !delivery.sendPage(ctx, caughtUp.events) {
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

func (d *socketEventDelivery) send(ctx context.Context, event relayedEvent) bool {
	if !d.refresh(ctx) {
		return false
	}
	return d.stream.SendWait(ctx, liveEventFrameAt(d.sub, event, d.epoch)) == nil
}

func (d *socketEventDelivery) sendPage(ctx context.Context, events []relayedEvent) bool {
	for _, event := range events {
		if !d.send(ctx, event) {
			return false
		}
	}
	return true
}

// refresh repairs only the frames the writer discarded, not the still-queued
// relay events or the unread part of a replay. Combining those ranges could
// exceed the replay limit even though the original replay fit.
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
		if err := d.rereadDiscarded(after, progress.dropped); err != nil {
			endEventsBehind(ctx, d.stream, d.sub, after, eventsEnd{reason: "could not recover events discarded on access change", err: err})
			return false
		}
		for _, frame := range progress.dropped {
			frame.epoch = d.epoch
			if d.stream.SendWait(ctx, frame) != nil {
				return false
			}
		}
	}
}

func (d *socketEventDelivery) rereadDiscarded(after int64, frames []LiveEventFrame) error {
	last := frames[len(frames)-1]
	// Check the last row's identity in the read itself. A reset between the
	// notification and this query must not match new events against old IDs.
	rows, err := d.server.readEventRows(d.ctx, model.Actor{}, eventSelect+`
		where e.id > $1 and e.id <= $2
		  and exists (select 1 from events c where c.id = $2 and c.created_at = $3)
		order by e.id asc limit $4
	`, after, last.position, last.createdAt, len(frames)+1)
	if err != nil {
		return err
	}
	if len(rows) != len(frames) {
		return errSocketEventLogChanged
	}
	// Keep the encoding the client would have received before the notice.
	// An event's read-time decorations can change without changing its ID.
	for i, event := range rows {
		if event.ID != frames[i].position || !event.CreatedAt.Equal(frames[i].createdAt) {
			return errSocketEventLogChanged
		}
	}
	return nil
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

// LogValue builds the group in one buffer of the four attributes it can hold, with no slice per
// count.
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

// String is the measure as a line logs it: unknown, exact or at_least.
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
		if err := s.deps.Store.Pool.QueryRow(ctx, `
			select count(*) from (select 1 from events where id > $1 and id <= $2 order by id limit $3) as behind
		`, from, published, maxLiveReplay+1).Scan(&behind); err != nil {
			return eventReplay{}, err
		}
	}
	if behind > maxLiveReplay {
		return eventReplay{start: published, after: published, lag: replayLag{events: lagAtLeast(behind)}}, nil
	}
	lag := replayLag{events: lagExactly(behind)}
	// The socket reader is carried on ctx. Keep the existing author-independent
	// rendering of the shared feed: an ask reserved for its author carries no detail here.
	// The prior cursor check and this read are separate statements. Bind the
	// replay to its old head in the same snapshot as the rows, even if a
	// reset has already reused some of their IDs.
	missed, err := s.readEventRows(ctx, model.Actor{}, eventSelect+`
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
	next, err := s.eventRelay.subscribe(ctx, liveEventsBuffer)
	if err != nil {
		return relaySubscription{}, eventReplay{}, eventsEnd{reason: "could not subscribe to the event stream relay", err: err}
	}
	if next.ended != previous {
		next.cancel()
		return relaySubscription{}, eventReplay{}, eventsEnd{reason: "the event relay ended during catch-up"}
	}
	head, cursorAt, behind, err := eventSubscriptionCheck(ctx, s.deps.Store.Pool, next.head, &after)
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

func liveEventFrameAt(sub string, event relayedEvent, epoch <-chan struct{}) LiveEventFrame {
	frame := liveEventFrame(sub, event)
	frame.epoch, frame.position, frame.createdAt = epoch, event.Event.ID, event.Event.CreatedAt
	return frame
}

func encodeLiveEvent(event model.Event) ([]byte, error) {
	event.Trees = eventDisplayTrees(event)
	return json.Marshal(event)
}
