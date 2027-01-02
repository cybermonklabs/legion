package access

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire"
	wireevents "github.com/sjawhar/envoy/dispatchwire/events"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	maxLiveReplay      = 3000
	maxLiveReplayBytes = 16 << 20
	liveEventsBuffer   = 64
)

func (s *Server) StartEventsView(ctx context.Context, stream core.LiveStreamer, sub string, view core.LiveView, resume *core.EventsLiveResume) (core.LiveSubscription, *dispatchwire.LiveError) {
	if view.SessionID != nil {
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
	return s.StartEventsSubscription(ctx, stream, sub, since), nil
}

func (s *Server) StartEventsSubscription(ctx context.Context, stream core.LiveStreamer, sub string, since *int64) core.LiveSubscription {
	return s.RunSubscription(ctx, &s.Subscriptions, func(ctx context.Context) { s.feedEvents(ctx, stream, sub, since) })
}

func (s *Server) feedEvents(ctx context.Context, stream core.LiveStreamer, sub string, since *int64) {
	subscribedAt := s.Clock().Now()
	replacedFrom := int64(-1)
	var subscription events.RelaySubscription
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

	if !access.SeesEveryRow(socketViewer(readerCtx)) {
		if readerCtx, epoch, err = s.renewedSocketView(ctx, stream); err != nil {
			s.endEventsAfterFailure(ctx, stream, sub, since, eventsEnd{reason: "could not resolve the socket's viewer", err: err})
			return
		}
	}
	replay, err := s.resolveEventReplay(readerCtx, since, subscription, resumeHeld, replacedFrom, behind)
	if err != nil {
		through := subscription.Head
		s.endEventsAfterFailure(ctx, stream, sub, since, eventsEnd{reason: "could not read the event log", err: err, through: &through, lag: replay.lag})
		return
	}
	viewer := socketViewer(readerCtx)
	losses, err := access.LossesSince(ctx, s.Deps.Store.Pool, viewer, replay.start)
	if err != nil {
		s.endEventsAfterFailure(ctx, stream, sub, since, eventsEnd{reason: "could not read whether the reader lost a project", err: err, lag: replay.lag})
		return
	}
	replay.complete = replay.complete && !losses.Any
	if stream.SendWait(ctx, liveEventsStart(sub, replay.start, replay.complete)) != nil {
		return
	}
	delivery := socketEventDelivery{
		server: s.Server, stream: stream, sub: sub, subscribed: subscribedAt, start: replay.start, ctx: readerCtx, viewer: viewer, epoch: epoch, ended: subscription.Ended,
		toldHidings: losses.Hidings,
	}
	if !delivery.sendPage(ctx, replay.start, replay.events, replay.readFor) {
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
				page := withWaitingEvents([]events.RelayedEvent{event}, subscription.Events)
				if !delivery.sendPage(ctx, after, page, nil) {
					return
				}
				after = page[len(page)-1].Event.ID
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
		if !delivery.sendPage(ctx, after, caughtUp.events, caughtUp.readFor) {
			slog.Info("dispatch: an events subscription stopped before it queued its catch-up", "sub", sub, "after", after, "through", caughtUp.after, "lag", caughtUp.lag)
			return
		}
		slog.Info("dispatch: an events subscription caught up from the event log after a relay drop", "sub", sub, "after", after, "through", caughtUp.after, "lag", caughtUp.lag)
		after = caughtUp.after
	}
}

type socketEventDelivery struct {
	server      *core.Server
	stream      core.LiveStreamer
	sub         string
	subscribed  time.Time
	start       int64
	ctx         context.Context
	viewer      model.Viewer
	epoch       <-chan struct{}
	ended       <-chan struct{}
	toldHidings []int64
}

func withWaitingEvents(page []events.RelayedEvent, feed <-chan events.RelayedEvent) []events.RelayedEvent {
	for len(page) < liveEventsBuffer {
		select {
		case event, open := <-feed:
			if !open {
				return page
			}
			if event.Event.ID > page[len(page)-1].Event.ID {
				page = append(page, event)
			}
		default:
			return page
		}
	}
	return page
}

func (d *socketEventDelivery) sendPage(ctx context.Context, after int64, page []events.RelayedEvent, readFor *model.Viewer) bool {
	var hidden []int64
	var names pageNames
	var judgedEpoch <-chan struct{}
	for index := range page {
		if !d.refresh(ctx) {
			return false
		}
		again, ok := d.followAccessEvent(ctx, page[index].Event, after)
		if !ok {
			return false
		}
		if index == 0 || again || judgedEpoch != d.epoch {
			var err error
			if readFor, err = d.readAgain(page[index:], readFor); err == nil {
				hidden, err = d.hiddenEvents(page[index:])
			}
			if err != nil {
				endEventsBehind(ctx, d.stream, d.sub, after, eventsEnd{reason: "could not read which events the reader sees", err: err})
				return false
			}
			if names, err = d.namesOf(page[index:], hidden); err != nil {
				endEventsBehind(ctx, d.stream, d.sub, after, eventsEnd{reason: "could not read what the events name", err: err})
				return false
			}
			judgedEpoch = d.epoch
		}
		event := page[index]
		if _, skip := slices.BinarySearch(hidden, event.Event.ID); skip {
			after = event.Event.ID
			continue
		}
		err := d.cut(&event, &names)
		if d.leavesOut(event.Event, err) {
			after = event.Event.ID
			continue
		}
		if err != nil {
			endEventsBehind(ctx, d.stream, d.sub, after, eventsEnd{reason: "could not project an event", err: err})
			return false
		}
		if d.stream.SendWait(ctx, d.frameOf(event)) != nil {
			return false
		}
		after = event.Event.ID
	}
	return true
}

func (d *socketEventDelivery) readAgain(page []events.RelayedEvent, readFor *model.Viewer) (*model.Viewer, error) {
	every := access.SeesEveryRow(d.viewer)
	if readFor == nil && every || readFor != nil && access.SeesEveryRow(*readFor) == every && readFor.Open == d.viewer.Open && slices.Equal(readFor.Sees, d.viewer.Sees) {
		return readFor, nil
	}
	viewer := d.viewer
	return &viewer, Of(d.server).readContent(d.ctx, viewer, page)
}

func (s *Server) readContent(ctx context.Context, viewer model.Viewer, page []events.RelayedEvent) error {
	caller, _ := model.SocketReader(ctx)
	places := make(map[int64]int, len(page))
	var asReader, asOwner []int64
	relayedEvents := make([]model.Event, 0, len(page))
	for _, relayed := range page {
		relayedEvents = append(relayedEvents, relayed.Event)
	}
	spelling := func(target string) string { return target }
	if !access.SeesEveryRow(viewer) {
		var err error
		if spelling, err = core.ReceiptSights(ctx, s.Database(), relayedEvents); err != nil {
			return err
		}
	}
	for index, relayed := range page {
		event, held := relayed.Event, relayed.Encoded != nil
		switch {
		case access.SeesEveryRow(viewer), !held && givenPastTheRowRules(caller, viewer, event):
			asOwner = append(asOwner, event.ID)
		case held && (event.Type == model.ControllerFeedEventType || givenPastTheRowRules(caller, viewer, event) || seesEvent(caller, viewer, event, spelling) == eventHidden):
			continue
		default:
			asReader = append(asReader, event.ID)
		}
		places[event.ID] = index
	}
	byID := core.EventSelect + `
		where e.id = any($1)
		order by e.id asc
	`
	var rows []model.Event
	if len(asReader) > 0 {
		var err error
		if rows, err = s.ReadEventRowsFor(ctx, viewer, byID, asReader); err != nil {
			return err
		}
		if len(rows) != len(asReader) && !s.Deps.Requests.Pool.IsRequest() {
			return errSocketEventLogChanged
		}
	}
	if len(asOwner) > 0 {
		owned, err := s.ReadEventRows(core.WithHeldViewer(ctx, *model.ServerViewer), model.Actor{}, byID, asOwner)
		if err != nil {
			return err
		}
		if len(owned) != len(asOwner) {
			return errSocketEventLogChanged
		}
		rows = append(rows, owned...)
	}
	for _, index := range places {
		page[index].Encoded = nil
	}
	for _, row := range rows {
		relayed := &page[places[row.ID]]
		if !row.CreatedAt.Equal(relayed.Event.CreatedAt) {
			return errSocketEventLogChanged
		}
		encoded, err := core.EncodeLiveEvent(row)
		if err != nil {
			return err
		}
		*relayed = events.RelayedEvent{Event: row, Encoded: encoded}
	}
	return nil
}

type payloadJudgement struct {
	change func(event model.Event) (accessChange, error)
	given  func(caller model.Actor, viewer model.Viewer, event model.Event) bool
}

var judgedByPayload = map[string]payloadJudgement{
	model.ProjectAccessChangedEventType: {change: projectAccessChange},
	model.ProjectCreatedEventType:       {change: projectCreation},
	model.AccessGroupChangedEventType:   {change: func(model.Event) (accessChange, error) { return accessChange{staysPublic: true}, nil }},
	wireevents.GitHubRepositoryInvalidatedEvent: {given: func(model.Actor, model.Viewer, model.Event) bool {
		return true
	}},
	model.UserAgentStateUpdatedEventType: {given: ownAgentMark},
}

func givenPastTheRowRules(caller model.Actor, viewer model.Viewer, event model.Event) bool {
	given := judgedByPayload[event.Type].given
	return given != nil && given(caller, viewer, event)
}

func ownAgentMark(caller model.Actor, viewer model.Viewer, event model.Event) bool {
	return access.AtOwnSignIn(caller) && markOf(viewer.Person, event)
}

func (d *socketEventDelivery) leavesOut(event model.Event, err error) bool {
	var undecodable *core.UndecodablePlanError
	if !errors.As(err, &undecodable) {
		return false
	}
	d.server.Log().Warn("dispatch: an events subscription leaves out a recorded plan that does not decode", "event_id", event.ID, "event_type", event.Type, "error", err)
	return true
}

type pageNames struct {
	core.EventNames
	viewer                 model.Viewer
	hides                  func(contracts.DispatchWorkflowActor) bool
	seesUnknownReplySource func() bool
}

func (d *socketEventDelivery) namesOf(page []events.RelayedEvent, hidden []int64) (pageNames, error) {
	page = slices.DeleteFunc(slices.Clone(page), func(event events.RelayedEvent) bool {
		_, skip := slices.BinarySearch(hidden, event.Event.ID)
		return skip
	})
	viewer, err := d.currentViewer(page)
	if err != nil {
		return pageNames{}, err
	}
	names := pageNames{viewer: viewer}
	if access.SeesEveryRow(viewer) {
		return names, nil
	}
	var placed []contracts.DispatchWorkflowActor
	shown := make([]model.Event, 0, len(page))
	for _, event := range page {
		agents, err := contracts.FindDispatchAgents(event.Encoded)
		if err != nil {
			return pageNames{}, fmt.Errorf("event %d: %w", event.Event.ID, err)
		}
		placed, shown = append(placed, agents.Placed()...), append(shown, event.Event)
	}
	reader := store.WithViewer(d.ctx, core.StoreViewerOf(viewer))
	sessions, readable, unread := checkkit.Of(d.server).ReadEventNames(reader, d.server.Deps.Requests.Pool, viewer, shown)
	for _, session := range sessions {
		placed = append(placed, contracts.DispatchWorkflowActor{Kind: "session", ID: session})
	}
	hides, unasked := d.server.HiddenAgents(d.ctx, viewer, placed)
	if err := errors.Join(unread, unasked); err != nil {
		d.server.Log().WarnContext(d.ctx, "dispatch: live events leave out agents, check results, answered messages or cited items, or give each run of a step the attempt 1, since it could not be read which of them the reader sees",
			append([]any{"sub", d.sub}, apirefusal.LogFields(err)...)...)
	}
	names.hides, names.EventNames, names.seesUnknownReplySource = hides, readable, d.server.EventSeesUnknownReplySource(d.ctx, viewer)
	names.SeesSession = func(session string) bool {
		return !hides(contracts.DispatchWorkflowActor{Kind: "session", ID: session})
	}
	return names, nil
}

func (d *socketEventDelivery) currentViewer(page []events.RelayedEvent) (model.Viewer, error) {
	caller, _ := model.SocketReader(d.ctx)
	related := func(event events.RelayedEvent) bool {
		return contracts.ProjectableDispatchRelationships(event.Event.Type).Needed()
	}
	if caller.Credential == nil || d.viewer.All || !slices.ContainsFunc(page, related) {
		return d.viewer, nil
	}
	if access.SeesEveryRow(d.viewer) {
		// A shared read that failed falls back to this page's own, so one failure does not end every open page at once.
		if restrictions, err := Of(d.server).restrictionsFromNow(d.ctx); err == nil && !restrictions.HideFrom(d.viewer) {
			return d.viewer, nil
		}
	}
	return d.server.ViewerOf(d.ctx, caller)
}

func (d *socketEventDelivery) cut(event *events.RelayedEvent, names *pageNames) error {
	if access.SeesEveryRow(names.viewer) {
		return nil
	}
	changed, err := d.server.ProjectEventRelationships(d.ctx, &event.Event, names.viewer, names.seesUnknownReplySource, names.EventNames)
	if err != nil {
		return err
	}
	if event.Event.Type == wireevents.GitHubRepositoryInvalidatedEvent && !names.viewer.Open {
		event.Event.Payload = wireevents.GitHubRepositoryInvalidatedEventPayload{RepositoryIDs: []string{}, EveryRepository: true}
		changed = true
	}
	if changed {
		if event.Encoded, err = core.EncodeLiveEvent(event.Event); err != nil {
			return err
		}
	}
	event.Encoded, err = withoutHiddenOrigins(event.Encoded, names.viewer, names.hides)
	return err
}

func withoutHiddenOrigins(encoded []byte, viewer model.Viewer, hides func(contracts.DispatchWorkflowActor) bool) ([]byte, error) {
	agents, err := contracts.FindDispatchAgents(encoded)
	if err != nil {
		return nil, err
	}
	return agents.HideOrigins(hides, core.NamesDaemonTo(viewer)), nil
}

const liveEventReaderSQL = `(select arg from record_visibility)`

var liveEventOfEveryProjectSQL = access.OpenClause(liveEventReaderSQL) + ` and (not ` + access.ViewerFlag(liveEventReaderSQL, "private") + ` or ` +
	access.EveryProjectClause(liveEventReaderSQL) + `)`

var liveEventVisibleSQL = `(case when ` + store.UnjudgedEventTypeSQL("e.type") + ` then ` + liveEventOfEveryProjectSQL + `
	when e.type in ` + workflowRecordTypesSQL + ` then ` + workflowRecordVisibleSQL + `
	when e.type = '` + model.UserAgentStateUpdatedEventType + `' then ` + access.SessionClause(`e.payload->>'session_id'`, liveEventReaderSQL) + `
	when ` + directConversationEventSQL + ` and ` + directConversationSessionSQL + ` is not null then
		` + access.DirectEventClause("e.type", core.ConversationPostSQL, liveEventReaderSQL) + `
	else ` + liveEventOfEveryProjectSQL + ` end)`

func (d *socketEventDelivery) hiddenEvents(page []events.RelayedEvent) ([]int64, error) {
	caller, _ := model.SocketReader(d.ctx)
	_, _, personJudged := directConversationReader(caller)
	seesAll := access.SeesEveryRow(d.viewer)
	spelling := func(target string) string { return target }
	if !seesAll {
		relayed := make([]model.Event, 0, len(page))
		for _, event := range page {
			relayed = append(relayed, event.Event)
		}
		var err error
		if spelling, err = core.ReceiptSights(d.ctx, d.server.Database(), relayed); err != nil {
			return nil, err
		}
	}
	var hidden, asked []int64
	var written []time.Time
	for _, relayed := range page {
		event := relayed.Event
		sight := eventSeen
		switch {
		case relayed.Encoded == nil, event.Type == model.ControllerFeedEventType:
			sight = eventHidden
		case !seesAll:
			sight = seesEvent(caller, d.viewer, event, spelling)
		}
		switch {
		case sight == eventHidden:
			hidden = append(hidden, event.ID)
		case sight == eventAsked, slices.Contains(model.RecordEventTypes, event.Type), event.Type == model.CheckInReminded,
			personJudged && core.DirectConversationEvent(event):
			asked, written = append(asked, event.ID), append(written, event.CreatedAt)
		}
	}
	if len(asked) == 0 {
		return hidden, nil
	}
	credential, err := access.CredentialArgument(caller)
	if err != nil {
		return nil, err
	}
	arguments := []any{asked, written, credential}
	visible := liveEventVisibleSQL
	if person, judged := directConversationEventVisibleSQL(caller, &arguments); judged {
		visible += ` and ` + person
	}
	ctx, pool := d.ctx, d.server.Deps.Store.Pool
	if !seesAll {
		ctx, pool = store.WithViewer(ctx, core.StoreViewerOf(d.viewer)), d.server.Deps.Requests.Pool
	}
	rows, err := pool.Query(ctx, workflowRecordVisibilitySQL("$3")+`select e.id, `+visible+`
		from unnest($1::bigint[], $2::timestamptz[]) as asked(id, created_at)
		join events e on e.id = asked.id and e.created_at = asked.created_at
	`, arguments...)
	if err != nil {
		return nil, err
	}
	var id int64
	var seen bool
	judged := make([]int64, 0, len(asked))
	if _, err := pgx.ForEachRow(rows, []any{&id, &seen}, func() error {
		judged = append(judged, id)
		if !seen {
			hidden = append(hidden, id)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if len(judged) != len(asked) {
		if !pool.IsRequest() {
			return nil, errSocketEventLogChanged
		}
		slices.Sort(judged)
		for _, id := range asked {
			if _, found := slices.BinarySearch(judged, id); !found {
				hidden = append(hidden, id)
			}
		}
	}
	slices.Sort(hidden)
	return hidden, nil
}

type eventSight int

const (
	eventHidden eventSight = iota
	eventSeen
	eventAsked
)

var personalEventTypes = []string{model.UserStateUpdatedEventType, model.UserThreadStateUpdatedEventType}

func seesEvent(caller model.Actor, viewer model.Viewer, event model.Event, spelling func(string) string) eventSight {
	if !store.JudgesEventType(event.Type) {
		return eventAsked
	}
	if !core.ReadsReceipt(viewer, event, spelling) {
		return eventHidden
	}
	switch event.Type {
	case wireevents.GitHubRepositoryInvalidatedEvent:
		return eventSeen
	case model.PriorityUpdatedEventType:
		return seenIf(viewer.Open)
	case model.RoleUndeliveredEventType, model.ResultSuperseded.Type():
		return eventAsked
	case model.UserAgentStateUpdatedEventType:
		switch {
		case ownAgentMark(caller, viewer, event):
			return eventSeen
		case !viewer.Open:
			return eventHidden
		default:
			return eventAsked
		}
	}
	switch {
	case event.Project == "":
		return eventAsked
	case !viewer.Reads(event.Project):
		return eventHidden
	case !viewer.Open && slices.Contains(personalEventTypes, event.Type):
		return seenIf(markOf(viewer.Person, event))
	}
	if contracts.DispatchSecondIssueField(event.Type) == "" {
		return eventSeen
	}
	decoded, _ := decodedEvent(event)
	key, _ := model.SecondIssue(decoded)
	second, named := contracts.IssueProject(key)
	if !named {
		return eventAsked
	}
	return seenIf(viewer.Reads(second))
}

func seenIf(sees bool) eventSight {
	if sees {
		return eventSeen
	}
	return eventHidden
}

func markOf(person string, event model.Event) bool {
	var login string
	decoded, _ := decodedEvent(event)
	switch mark := model.DecodedEventPayload(decoded).(type) {
	case model.UserStateEventPayload:
		login = mark.Login
	case model.UserThreadStateEventPayload:
		login = mark.Login
	case model.UserAgentStateEventPayload:
		login = mark.Login
	case model.UndecodedEventPayload:
		login = model.StoredPayloadString(mark, "login")
	}
	return person != "" && model.CanonicalLogin(login) == person
}

func storedPayload[T any](declared model.EventPayload[T], event model.Event) (T, error) {
	decoded, err := decodedEvent(event)
	if err != nil {
		var none T
		return none, err
	}
	return declared.Payload(decoded)
}

func decodedEvent(event model.Event) (model.Event, error) {
	stored, raw := event.Payload.(json.RawMessage)
	if !raw {
		return event, nil
	}
	payload, err := model.DecodeEventPayload(event.Type, stored)
	if err != nil {
		payload = model.UndecodedEventPayload(stored)
	}
	event.Payload = payload
	return event, err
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
		d.ctx, d.epoch, err = (&Server{Server: d.server}).socketViewContext(ctx, d.stream)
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
	rows, err := Of(d.server).loggedEvents(d.ctx, d.viewer, `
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
	limited := !access.SeesEveryRow(d.viewer)
	page := make([]events.RelayedEvent, len(rows))
	for i, event := range rows {
		if event.ID != frames[i].Position || !event.CreatedAt.Equal(frames[i].CreatedAt) {
			return errSocketEventLogChanged
		}
		page[i].Event = event
		if limited {
			continue
		}
		if page[i].Encoded, err = core.EncodeLiveEvent(event); err != nil {
			return err
		}
	}
	if limited {
		if err := Of(d.server).readContent(d.ctx, d.viewer, page); err != nil {
			return err
		}
	}
	hidden, err := d.hiddenEvents(page)
	if err != nil {
		return err
	}
	names, err := d.namesOf(page, hidden)
	if err != nil {
		return err
	}
	for i := range page {
		if _, skip := slices.BinarySearch(hidden, page[i].Event.ID); skip {
			frames[i].Wire.Event = nil
			continue
		}
		err := d.cut(&page[i], &names)
		if d.leavesOut(page[i].Event, err) {
			frames[i].Wire.Event = nil
			continue
		}
		if err != nil {
			return err
		}
		frames[i].Wire.Event = page[i].Encoded
	}
	return nil
}

var errSocketEventLogChanged = errors.New("the event log changed while recovering socket frames")

//carry:part live_events_replay.go

func (s *Server) endEventsAfterFailure(ctx context.Context, stream core.LiveStreamer, sub string, since *int64, end eventsEnd) {
	if ctx.Err() != nil {
		return
	}
	s.Log().Warn("dispatch: an events subscription "+end.reason+"; it ends, and its page subscribes again", "error", end.err)
	if s.Clock().Sleep(ctx, events.EventRelayRetry) != nil {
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

func liveEventFrame(sub string, event events.RelayedEvent) core.LiveEventFrame {
	return core.LiveEventFrame{
		Type: "event", Sub: sub, ID: strconv.FormatInt(event.Event.ID, 10), Event: event.Encoded,
	}
}

func (d *socketEventDelivery) frameOf(event events.RelayedEvent) core.QueuedLiveEvent {
	return core.QueuedLiveEvent{
		Wire:       liveEventFrame(d.sub, event),
		Epoch:      d.epoch,
		Position:   event.Event.ID,
		CreatedAt:  event.Event.CreatedAt,
		Subscribed: d.subscribed,
	}
}
