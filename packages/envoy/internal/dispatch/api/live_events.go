package api

import (
	"context"

	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	maxLiveReplay      = 3000
	maxLiveReplayBytes = 16 << 20
	liveEventsBuffer   = 64
)

func (s *server) startEventsView(ctx context.Context, stream core.LiveStreamer, sub string, view core.LiveView, resume *core.EventsLiveResume) (core.LiveSubscription, *dispatchwire.LiveError) {
	if view.Window != nil || view.Query != nil || view.At != nil || view.SessionID != nil {
		refusal := core.LiveRefusal(sub, apicode.InvalidFrame, "an events view names its kind and nothing else")
		return nil, &refusal
	}
	var since *int64
	if resume != nil {
		value, err := strconv.ParseInt(resume.Since, 10, 64)
		if err != nil || value < 0 {
			refusal := core.LiveRefusal(sub, apicode.InvalidFrame, "resume.since must be a decimal event id")
			return nil, &refusal
		}
		since = &value
	}
	return s.startEventsSubscription(ctx, stream, sub, since), nil
}

func (s *server) startEventsSubscription(ctx context.Context, stream core.LiveStreamer, sub string, since *int64) core.LiveSubscription {
	return runSubscription(ctx, func(ctx context.Context) { s.feedEvents(ctx, stream, sub, since) })
}

func (s *server) feedEvents(ctx context.Context, stream core.LiveStreamer, sub string, since *int64) {
	replacedFrom := int64(-1)
	var subscription core.RelaySubscription
	var subscribed bool
	defer func() {
		if subscribed {
			subscription.Cancel()
		}
	}()
	readerCtx, epoch, err := s.socketViewContext(ctx, stream)
	if err != nil {
		s.endEventsAfterFailure(ctx, stream, sub, since, eventsEnd{reason: "could not resolve the socket's viewer", err: err})
		return
	}
	var head int64
	var resumeHeld bool
	behind := -1
	for {
		next, err := s.EventRelay.Subscribe(ctx, liveEventsBuffer)
		if err != nil {
			s.endEventsAfterFailure(ctx, stream, sub, since, eventsEnd{reason: "could not subscribe to the event stream relay", err: err})
			return
		}
		if subscribed {
			subscription.Cancel()
		}
		subscription, subscribed = next, true
		var cursorAt *time.Time
		if head, cursorAt, behind, resumeHeld, err = eventSubscriptionCheck(ctx, s.Deps.Store.Pool, subscription.Head, since); err != nil {
			s.endEventsAfterFailure(ctx, stream, sub, since, eventsEnd{reason: "could not read the event log's head", err: err})
			return
		}
		if !events.EventLogWasReset(subscription.Head, subscription.HeadAt, head, cursorAt) {
			break
		}
		if since == nil && replacedFrom < 0 {
			if replacedFrom, err = s.eventLogUnbrokenThrough(ctx); err != nil {
				s.endEventsAfterFailure(ctx, stream, sub, since, eventsEnd{reason: "could not read the event log's unbroken ids", err: err})
				return
			}
		}
		subscription.Wake()
		for open := true; open; {
			select {
			case <-ctx.Done():
				return
			case _, open = <-subscription.Events:
			}
		}
	}

	replay, err := s.resolveEventReplay(readerCtx, since, subscription, resumeHeld, replacedFrom, behind)
	if err != nil {
		through := subscription.Head
		s.endEventsAfterFailure(ctx, stream, sub, since, eventsEnd{reason: "could not read the event log", err: err, through: &through, lag: replay.lag})
		return
	}
	viewer, held := socketViewer(readerCtx)
	var losses access.Losses
	if held {
		if losses, err = access.LossesSince(ctx, s.Deps.Store.Pool, viewer, replay.start); err != nil {
			s.endEventsAfterFailure(ctx, stream, sub, since, eventsEnd{reason: "could not read whether the reader lost a project", err: err, lag: replay.lag})
			return
		}
		replay.complete = replay.complete && !losses.Any
	}
	if stream.SendWait(ctx, liveEventsStart(sub, replay.start, replay.complete)) != nil {
		return
	}
	delivery := socketEventDelivery{
		server: s, stream: stream, sub: sub, start: replay.start, ctx: readerCtx, viewer: viewer, epoch: epoch, ended: subscription.Ended,
		toldHidings: losses.Hidings,
	}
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
		case event, open := <-subscription.Events:
			if open {
				if event.Event.ID <= after {
					continue
				}
				if !delivery.sendPage(ctx, after, []core.RelayedEvent{event}) {
					return
				}
				after = event.Event.ID
				continue
			}
		}
		select {
		case <-subscription.Ended:
			endEventsBehind(ctx, stream, sub, after, eventsEnd{reason: "the event relay ended its run: the event log was reset, or the server is shutting down"})
			return
		default:
		}
		slog.Info("dispatch: the event relay dropped an events subscription that fell behind", "sub", sub, "after", after, "lag", replayLag{})
		if !delivery.refresh(ctx) {
			return
		}
		next, caughtUp, end := s.resumeEvents(delivery.ctx, subscription.Ended, after)
		if end.reason != "" {
			endEventsBehind(ctx, stream, sub, after, end)
			return
		}
		subscription.Cancel()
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
	server      *server
	stream      core.LiveStreamer
	sub         string
	start       int64
	ctx         context.Context
	viewer      model.Viewer
	epoch       <-chan struct{}
	ended       <-chan struct{}
	toldHidings []int64
}

func (d *socketEventDelivery) sendPage(ctx context.Context, after int64, events []core.RelayedEvent) bool {
	var viewer model.Viewer
	var seesUnknownReplySource func() bool
	var resolvedEpoch <-chan struct{}
	var resolved bool
	for _, event := range events {
		if !d.refresh(ctx) {
			return false
		}
		again, ok := d.followAccessEvent(ctx, event.Event, after)
		if !ok {
			return false
		}
		resolved = resolved && !again
		visible, err := d.eventVisible(event.Event)
		if err != nil {
			endEventsBehind(ctx, d.stream, d.sub, after, eventsEnd{reason: "could not read whether the reader sees the event", err: err})
			return false
		}
		if !visible {
			after = event.Event.ID
			continue
		}
		if liveEventNeedsProjection(event.Event.Type) {
			if !resolved || resolvedEpoch != d.epoch {
				var err error
				viewer, seesUnknownReplySource, err = d.eventProjection()
				if err != nil {
					endEventsBehind(ctx, d.stream, d.sub, after, eventsEnd{reason: "could not read the event viewer", err: err})
					return false
				}
				resolved, resolvedEpoch = true, d.epoch
			}
			if seesUnknownReplySource != nil {
				if !socketChildEventVisible(event.Event, viewer) {
					after = event.Event.ID
					continue
				}
				changed, err := d.server.ProjectEventRelationships(d.ctx, &event.Event, viewer, seesUnknownReplySource)
				if err == nil && changed {
					event.Encoded, err = core.EncodeLiveEvent(event.Event)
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
	}
	return true
}

func liveEventNeedsProjection(kind string) bool {
	return contracts.IsDispatchChildEvent(kind) || contracts.ProjectableDispatchRelationships(kind).Needed()
}

func socketChildEventVisible(event model.Event, viewer model.Viewer) bool {
	if !contracts.IsDispatchChildEvent(event.Type) {
		return true
	}
	raw, ok := event.Payload.(json.RawMessage)
	if !ok {
		return false
	}
	var payload struct {
		Child string `json:"child_key"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return false
	}
	project, valid := contracts.IssueProject(payload.Child)
	return valid && slices.Contains(viewer.Sees, project)
}

// eventVisible is whether the reader sees event: a change of a project's access by that project
// (accessEventVisible), a workflow record by its issue's project (workflowRecordVisible), and an
// event of a direct conversation by the person rule (directConversationEventVisible).
func (d *socketEventDelivery) eventVisible(event model.Event) (bool, error) {
	if !d.accessEventVisible(event) {
		return false, nil
	}
	visible, err := d.workflowRecordVisible(event)
	if err != nil || !visible {
		return visible, err
	}
	return d.directConversationEventVisible(event)
}

// eventReader is the caller the delivery reads for: the socket's, else the request's. all is true
// for a reader that sees every row, and named is false where the context names no caller at all.
func (d *socketEventDelivery) eventReader() (caller model.Actor, all, named bool) {
	if caller, socket := model.SocketReader(d.ctx); socket {
		return caller, false, true
	}
	if viewer, held := core.ViewerFrom(d.ctx); held && viewer.All {
		return model.Actor{}, true, true
	}
	request, ok := d.ctx.Value(core.RequestViewerKey{}).(*core.LazyViewer)
	if !ok {
		return model.Actor{}, false, false
	}
	return request.Caller, false, true
}

func (d *socketEventDelivery) workflowRecordVisible(event model.Event) (bool, error) {
	if event.Type != model.StepRecordedEventType && event.Type != model.PlanRecordedEventType {
		return true, nil
	}
	caller, all, named := d.eventReader()
	if all || !named {
		return all, nil
	}
	credential, err := access.CredentialArgument(caller)
	if err != nil {
		return false, err
	}
	var visible bool
	err = d.server.Deps.Store.Pool.QueryRow(d.ctx, workflowRecordVisibilitySQL("$3")+`select `+workflowRecordVisibleSQL+`
		from events e
		where e.id = $1 and e.created_at = $2
	`, event.ID, event.CreatedAt, credential).Scan(&visible)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, errSocketEventLogChanged
	}
	return visible, err
}

// directConversationEventVisible holds an event of a direct conversation to the person rule, as
// the event log's reads hold it (directConversationEventVisibleSQL), with one read of the event's
// row. Every other event, and a reader the rule does not judge or a context that names no caller,
// reads nothing.
func (d *socketEventDelivery) directConversationEventVisible(event model.Event) (bool, error) {
	if event.IssueKey != nil || !strings.HasPrefix(event.Type, "message.") && (event.ArtifactID != nil || !strings.HasPrefix(event.Type, "comment.")) {
		return true, nil
	}
	caller, all, named := d.eventReader()
	if all || !named {
		return true, nil
	}
	arguments := []any{event.ID, event.CreatedAt}
	condition, judged := directConversationEventVisibleSQL(caller, &arguments)
	if !judged {
		return true, nil
	}
	var visible bool
	err := d.server.Deps.Store.Pool.QueryRow(d.ctx, `select `+condition+`
		from events e where e.id = $1 and e.created_at = $2
	`, arguments...).Scan(&visible)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, errSocketEventLogChanged
	}
	return visible, err
}

func (d *socketEventDelivery) eventProjection() (model.Viewer, func() bool, error) {
	viewer, held := core.ViewerFrom(d.ctx)
	caller, socket := model.SocketReader(d.ctx)
	if socket {
		if caller.Viewer != nil {
			viewer, held = *caller.Viewer, true
		}
	} else if request, ok := d.ctx.Value(core.RequestViewerKey{}).(*core.LazyViewer); ok {
		caller = request.Caller
	}
	if !held || viewer.All {
		return viewer, nil, nil
	}
	if caller.Credential != nil {
		var err error
		viewer, err = d.server.ViewerOf(d.ctx, caller)
		if err != nil {
			return model.Viewer{}, nil, err
		}
	}
	if access.SeesEveryRow(viewer) {
		return viewer, nil, nil
	}
	return viewer, d.server.EventSeesUnknownReplySource(d.ctx, viewer), nil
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
		after := max(progress.Written, d.start)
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
		if !d.follow(ctx, after, nil) {
			return false
		}
		if len(progress.Dropped) == 0 {
			continue
		}
		if err := d.rereadDiscarded(after, progress.Dropped); err != nil {
			endEventsBehind(ctx, d.stream, d.sub, after, eventsEnd{reason: "could not recover events discarded on access change", err: err})
			return false
		}
		for _, frame := range progress.Dropped {
			if frame.Wire.Event == nil {
				continue
			}
			frame.Epoch = d.epoch
			if d.stream.SendWait(ctx, frame) != nil {
				return false
			}
		}
	}
}

func (d *socketEventDelivery) rereadDiscarded(after int64, frames []core.QueuedLiveEvent) error {
	last := frames[len(frames)-1]
	ids := make([]int64, len(frames))
	for i, frame := range frames {
		ids[i] = frame.Position
	}
	rows, err := d.server.ReadEventRows(core.WithHeldViewer(d.ctx, *model.ServerViewer), model.Actor{}, core.LiveEventSelect+`
		where e.id > $1 and e.id <= $2
		  and exists (select 1 from events c where c.id = $2 and c.created_at = $3)
		  and e.id = any($4)
		order by e.id asc
	`, after, last.Position, last.CreatedAt, ids)
	if err != nil {
		return err
	}
	if len(rows) != len(frames) {
		return errSocketEventLogChanged
	}
	var viewer model.Viewer
	var seesUnknownReplySource func() bool
	var resolved bool
	for i, event := range rows {
		if event.ID != frames[i].Position || !event.CreatedAt.Equal(frames[i].CreatedAt) {
			return errSocketEventLogChanged
		}
		visible, err := d.eventVisible(event)
		if err != nil {
			return err
		}
		if !visible {
			frames[i].Wire.Event = nil
			continue
		}
		if !liveEventNeedsProjection(event.Type) {
			continue
		}
		if !resolved {
			viewer, seesUnknownReplySource, err = d.eventProjection()
			if err != nil {
				return err
			}
			resolved = true
		}
		if seesUnknownReplySource != nil {
			if !socketChildEventVisible(event, viewer) {
				frames[i].Wire.Event = nil
				continue
			}
			if _, err := d.server.ProjectEventRelationships(d.ctx, &event, viewer, seesUnknownReplySource); err != nil {
				return err
			}
		}
		frames[i].Wire.Event, err = core.EncodeLiveEvent(event)
		if err != nil {
			return err
		}
	}
	return nil
}

var errSocketEventLogChanged = errors.New("the event log changed while recovering socket frames")

type eventReplay struct {
	events   []core.RelayedEvent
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

func (s *server) resolveEventReplay(ctx context.Context, since *int64, subscription core.RelaySubscription, resumeHeld bool, replacedFrom int64, behind int) (eventReplay, error) {
	published := subscription.Head
	if since == nil {
		if replacedFrom < 0 {
			return eventReplay{start: published, after: published}, nil
		}
		return s.replayThrough(ctx, min(replacedFrom, published), published, subscription.HeadAt, false, -1)
	}
	if !resumeHeld {
		return eventReplay{start: published, after: published}, nil
	}
	resume := *since
	if resume > published {
		return eventReplay{complete: true, start: resume, after: resume, lag: replayLag{events: lagExactly(0), bytes: lagExactly(0)}}, nil
	}
	return s.replayThrough(ctx, resume, published, subscription.HeadAt, true, behind)
}

func (s *server) replayThrough(ctx context.Context, from, published int64, publishedAt time.Time, complete bool, behind int) (eventReplay, error) {
	if behind < 0 {
		if err := s.Deps.Store.Pool.QueryRow(ctx, `
			select count(*) from (select 1 from events where id > $1 and id <= $2 order by id limit $3) as behind
		`, from, published, maxLiveReplay+1).Scan(&behind); err != nil {
			return eventReplay{}, err
		}
	}
	if behind > maxLiveReplay {
		return eventReplay{start: published, after: published, lag: replayLag{events: lagAtLeast(behind)}}, nil
	}
	lag := replayLag{events: lagExactly(behind)}
	missed, err := s.ReadEventRows(core.WithHeldViewer(ctx, *model.ServerViewer), model.Actor{}, core.LiveEventSelect+`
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
	replayed := make([]core.RelayedEvent, 0, len(missed))
	size := 0
	for _, event := range missed {
		encoded, err := core.EncodeLiveEvent(event)
		if err != nil {
			return eventReplay{lag: lag}, err
		}
		size += len(encoded)
		if size > maxLiveReplayBytes {
			lag.bytes = lagAtLeast(size)
			return eventReplay{start: published, after: published, lag: lag}, nil
		}
		replayed = append(replayed, core.RelayedEvent{Event: event, Encoded: encoded})
	}
	lag.bytes = lagExactly(size)
	return eventReplay{events: replayed, complete: complete, start: from, after: published, lag: lag}, nil
}

func (s *server) resumeEvents(ctx context.Context, previous <-chan struct{}, after int64) (core.RelaySubscription, eventReplay, eventsEnd) {
	next, err := s.EventRelay.Subscribe(ctx, liveEventsBuffer)
	if err != nil {
		return core.RelaySubscription{}, eventReplay{}, eventsEnd{reason: "could not subscribe to the event stream relay", err: err}
	}
	if next.Ended != previous {
		next.Cancel()
		return core.RelaySubscription{}, eventReplay{}, eventsEnd{reason: "the event relay ended during catch-up"}
	}
	head, cursorAt, behind, resumeHeld, err := eventSubscriptionCheck(ctx, s.Deps.Store.Pool, next.Head, &after)
	var end eventsEnd
	switch {
	case err != nil:
		end = eventsEnd{reason: "could not read the event log's head", err: err}
	case events.EventLogWasReset(next.Head, next.HeadAt, head, cursorAt):
		end = eventsEnd{reason: "the event log was reset"}
	default:
		caughtUp, err := s.resolveEventReplay(ctx, &after, next, resumeHeld, -1, behind)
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
	return core.RelaySubscription{}, eventReplay{}, end
}

func eventSubscriptionCheck(ctx context.Context, q core.Queryer, cursor int64, since *int64) (maxID int64, cursorAt *time.Time, behind int, resumeHeld bool, err error) {
	if err := q.QueryRow(ctx, `
		select coalesce((select max(id) from events), 0), (select created_at from events where id = $1),
			case when $2::bigint is null or $2::bigint > $1 then -1
			else (select count(*) from (select 1 from events where id > $2::bigint and id <= $1 order by id limit $3) as b)::int end,
			coalesce($2::bigint, 0) = 0 or exists (select 1 from events where id = $2::bigint)
	`, cursor, since, maxLiveReplay+1).Scan(&maxID, &cursorAt, &behind, &resumeHeld); err != nil {
		return 0, nil, 0, false, err
	}
	return maxID, cursorAt, behind, resumeHeld, nil
}

func (s *server) endEventsAfterFailure(ctx context.Context, stream core.LiveStreamer, sub string, since *int64, end eventsEnd) {
	if ctx.Err() != nil {
		return
	}
	s.Log().Warn("dispatch: an events subscription "+end.reason+"; it ends, and its page subscribes again", "error", end.err)
	if s.Clock().Sleep(ctx, core.EventRelayRetry) != nil {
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

func endEventsBehind(ctx context.Context, stream core.LiveStreamer, sub string, after int64, end eventsEnd) {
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

func liveEventFrame(sub string, event core.RelayedEvent) core.LiveEventFrame {
	return core.LiveEventFrame{
		Type: "event", Sub: sub, ID: strconv.FormatInt(event.Event.ID, 10), Event: event.Encoded,
	}
}

func liveEventFrameAt(sub string, event core.RelayedEvent, epoch <-chan struct{}) core.QueuedLiveEvent {
	return core.QueuedLiveEvent{
		Wire:      liveEventFrame(sub, event),
		Epoch:     epoch,
		Position:  event.Event.ID,
		CreatedAt: event.Event.CreatedAt,
	}
}
