package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type hubEventLog struct {
	position int64
	taken    events.Taken
}

func (l *hubEventLog) passTo(safe int64) {
	newest, _ := l.taken.Newest()
	l.position = max(l.position, min(safe, newest))
	l.taken.PassedBy(l.position)
}

func (h *DeliveryHub) seedEvents(g *hubGeneration) bool {
	log, p0, err := h.eventLogStart(g.readContext())
	if err != nil {
		if g.ctx.Err() == nil {
			slog.Warn("dispatch: delivery live hub could not read where the event log stands; retrying", "error", err)
		}
		return false
	}
	h.mu.Lock()
	g.log, g.p0 = log, p0
	for _, view := range g.views {
		view.p0Heard = nil
	}
	h.mu.Unlock()
	newest, _ := log.taken.Newest()
	h.hooks.note(deliveryHubNote{what: "events seeded", eventID: newest})
	return true
}

func (h *DeliveryHub) eventLogStart(ctx context.Context) (hubEventLog, map[string]struct{}, error) {
	pool, horizon := h.Server.Deps.Store.Pool, h.Server.Horizon()
	var log hubEventLog
	began, err := events.EventLogIdentity(ctx, pool)
	if err != nil {
		return log, nil, fmt.Errorf("read which event log stands before its start is read: %w", err)
	}
	floor, err := h.Server.EventMarks.LiveReadFloor(ctx, horizon, h.Server.BootMark)
	if err != nil {
		return log, nil, err
	}
	rows, err := pool.Query(ctx, `select id, created_at from events where id > $1 order by id`, floor)
	if err != nil {
		return log, nil, fmt.Errorf("read the events above %d: %w", floor, err)
	}
	var id int64
	var at time.Time
	if _, err := pgx.ForEachRow(rows, []any{&id, &at}, func() error { log.taken.Take(id, at); return nil }); err != nil {
		return log, nil, fmt.Errorf("read the events above %d: %w", floor, err)
	}
	if len(log.taken.IDs()) == 0 {
		if id, at, err = events.LastEventThrough(ctx, pool, floor); err != nil {
			return log, nil, fmt.Errorf("read the newest event through %d: %w", floor, err)
		}
		log.taken.Reached(id, at)
	}
	if _, err := horizon.Safe(ctx); err != nil {
		return log, nil, err
	}
	ended, err := events.EventLogIdentity(ctx, pool)
	if err != nil {
		return log, nil, fmt.Errorf("read which event log stands after its start was read: %w", err)
	}
	if ended != began {
		return log, nil, errors.New("the event log was reset while its start was read")
	}
	log.passTo(floor)
	p0, err := delivery.OpenP0Keys(ctx, pool)
	return log, p0, err
}

func (h *DeliveryHub) readEvents(g *hubGeneration) {
	if err := h.takeEvents(g); err != nil {
		h.retryRead(g, "dispatch: delivery live hub could not read the event log; retrying", err, &g.inbox.heard.events)
	}
}

func (h *DeliveryHub) takeEvents(g *hubGeneration) error {
	ctx, horizon := g.readContext(), h.Server.Horizon()
	for {
		safe := horizon.Proven()
		page, err := h.eventPage(ctx, &g.log)
		if err != nil {
			return err
		}
		if len(page) == 0 {
			reset, err := g.log.taken.LogWasReset(ctx, h.Server.Deps.Store.Pool)
			if err != nil {
				return err
			}
			if reset {
				h.restartEvents(g)
				return nil
			}
		}
		for _, event := range page {
			h.receive(g, event)
			g.log.taken.Take(event.ID, event.CreatedAt)
		}
		if len(page) < deliveryLivePage {
			g.log.passTo(safe)
			newest, _ := g.log.taken.Newest()
			h.hooks.note(deliveryHubNote{what: "events read", eventID: newest, through: g.log.position})
			break
		}
	}
	if len(g.log.taken.IDs()) == 0 {
		return nil
	}
	_, err := horizon.Safe(ctx)
	return err
}

func (h *DeliveryHub) restartEvents(g *hubGeneration) {
	newest, _ := g.log.taken.Newest()
	slog.Warn("dispatch: the event log was reset; the delivery live hub forgot its horizon and reads every view again", "newest_taken", newest)
	h.Server.Horizon().Reset()
	if !h.untilRead(g, h.seedEvents) {
		return
	}
	now := h.Clock.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dirtyAllLocked(g, now, deliveryMarkEventsReset)
}

var hubPayloadEvents = map[string]func(h *DeliveryHub, g *hubGeneration, event model.Event, payload json.RawMessage, now time.Time){
	"issue.created":          (*DeliveryHub).applyIssueLocked,
	"issue.updated":          (*DeliveryHub).applyIssueLocked,
	"issue.closed":           (*DeliveryHub).applyIssueLocked,
	"project.access_changed": (*DeliveryHub).applyAccessLocked,
}

func (h *DeliveryHub) eventPage(ctx context.Context, log *hubEventLog) ([]model.Event, error) {
	newest, newestAt := log.taken.Newest()
	rows, err := h.Server.Deps.Store.Pool.Query(ctx, `
		select id, created_at, type, issue_key, actor, case when type = any($6) then payload end
		from events
		where id > $1 and id not in (select unnest($2::bigint[]))
		  and ($3::bigint = 0 or exists (select from events newest where newest.id = $3 and newest.created_at = $4))
		order by id
		limit $5
	`, log.position, log.taken.IDs(), newest, newestAt, deliveryLivePage, slices.Collect(maps.Keys(hubPayloadEvents)))
	if err != nil {
		return nil, fmt.Errorf("read the events above %d: %w", log.position, err)
	}
	page, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Event, error) {
		var event model.Event
		var actor, payload []byte
		if err := row.Scan(&event.ID, &event.CreatedAt, &event.Type, &event.IssueKey, &actor, &payload); err != nil {
			return event, err
		}
		event.Payload = json.RawMessage(payload)
		if err := json.Unmarshal(actor, &event.Actor); err != nil {
			return event, fmt.Errorf("decode the actor of event %d: %w", event.ID, err)
		}
		return event, nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the events above %d: %w", log.position, err)
	}
	return page, nil
}

func (h *DeliveryHub) receive(g *hubGeneration, event model.Event) {
	now := h.Clock.Now()
	h.mu.Lock()
	h.applyEventLocked(g, event, now)
	h.mu.Unlock()
	h.hooks.note(deliveryHubNote{what: "event", eventID: event.ID})
}

func (h *DeliveryHub) applyIssueLocked(g *hubGeneration, event model.Event, payload json.RawMessage, now time.Time) {
	key, after, decided := issueEventP0(event.Type, payload)
	if key == "" && event.IssueKey != nil {
		key = *event.IssueKey
	}
	_, before := g.p0[key]
	if !decided {
		after = before
	}
	if after {
		g.p0[key] = struct{}{}
	} else {
		delete(g.p0, key)
	}
	if decided {
		for _, view := range g.views {
			if view.p0Heard != nil {
				view.p0Heard[key] = after
			}
		}
	}
	h.dirtyIssueLocked(g, key, before || after, now)
}

func (h *DeliveryHub) applyAccessLocked(g *hubGeneration, _ model.Event, payload json.RawMessage, now time.Time) {
	var access model.ProjectAccessEventPayload
	if err := json.Unmarshal(payload, &access); err == nil && access.Change == model.AccessVisibilityChanged {
		h.dirtyLegionProjectLocked(g, access.Project, now, deliveryMarkEvent)
		h.dirtyBoardsShowingLocked(g, access.Project, now)
	}
}

func (h *DeliveryHub) applyEventLocked(g *hubGeneration, event model.Event, now time.Time) {
	if apply := hubPayloadEvents[event.Type]; apply != nil {
		payload, _ := event.Payload.(json.RawMessage)
		apply(h, g, event, payload, now)
	}
	switch event.Type {
	case "issue.claimed", "issue.released":
		var key string
		if event.IssueKey != nil {
			key = *event.IssueKey
		}
		_, p0 := g.p0[key]
		h.dirtyIssueLocked(g, key, p0, now)
	case "architecture.synced":
		h.dirtyAllLocked(g, now, deliveryMarkEvent)
	}
	if event.IssueKey != nil && workflowstore.TellsOfRun(event.Type) {
		for _, view := range g.views {
			if LegionLiveView(view.spec.kind) && view.spec.issue == *event.IssueKey {
				h.markDirtyLocked(g, view, now, deliveryMarkLegionRun)
			}
		}
	}
	if event.Actor.Kind == "session" && event.Actor.ID != "" {
		origin := event.Actor.Origin
		if origin == nil || origin.SessionTitle == "" {
			return
		}
		title := origin.SessionTitle
		for _, view := range g.views {
			if view.showsSessionRetitled(event.Actor.ID, title) {
				h.markDirtyLocked(g, view, now, deliveryMarkEvent)
			}
			if view.reading {
				if view.heardSessions == nil {
					view.heardSessions = map[string]string{}
				}
				view.heardSessions[event.Actor.ID] = title
			}
		}
	}
}

func issueEventP0(eventType string, stored json.RawMessage) (key string, p0, decided bool) {
	payload, err := model.DecodeEventPayload(eventType, stored)
	if err != nil {
		return "", false, false
	}
	issue, ok := model.DecodedEventPayload(model.Event{Payload: payload}).(model.IssueEventPayload)
	if !ok {
		return "", false, false
	}
	switch {
	case issue.Status == "done":
		return issue.Key, false, true
	case !issue.NoResolvedPriority:
		return issue.Key, IsPriorityZero(issue.ResolvedPriority), true
	case issue.Priority != nil:
		return issue.Key, *issue.Priority == 0, true
	default:
		return issue.Key, false, false
	}
}

func (h *DeliveryHub) installP0Locked(g *hubGeneration, view *deliveryView, read deliveryViewRead, now time.Time) {
	if read.p0 == nil || view.p0Heard == nil || read.p0Read < g.p0Installed {
		return
	}
	for key, p0 := range view.p0Heard {
		if p0 {
			read.p0[key] = struct{}{}
		} else {
			delete(read.p0, key)
		}
	}
	for key := range g.p0 {
		if _, open := read.p0[key]; open {
			continue
		}
		for _, other := range g.views {
			if other != view {
				h.hearIssueLocked(g, other, key, true, now)
			}
		}
	}
	g.p0, g.p0Installed = read.p0, read.p0Read
}

func (h *DeliveryHub) dirtyIssueLocked(g *hubGeneration, key string, p0 bool, now time.Time) {
	for _, view := range g.views {
		h.hearIssueLocked(g, view, key, p0, now)
	}
}

func (h *DeliveryHub) hearIssueLocked(g *hubGeneration, view *deliveryView, key string, p0 bool, now time.Time) {
	if view.showsIssue(key, p0) {
		h.markDirtyLocked(g, view, now, deliveryMarkEvent)
	}
	if view.reading {
		if view.heardIssues == nil {
			view.heardIssues = map[string]bool{}
		}
		view.heardIssues[key] = view.heardIssues[key] || p0
	}
}

func (h *DeliveryHub) dirtyBoardsShowingLocked(g *hubGeneration, project string, now time.Time) {
	for _, view := range g.views {
		if view.spec.kind == LegionBoardView && view.spec.project != project && (view.reading || view.showsProject(project)) {
			h.markDirtyLocked(g, view, now, deliveryMarkEvent)
		}
	}
}

func (h *DeliveryHub) recheckHeardLocked(g *hubGeneration, view *deliveryView, now time.Time) {
	for key, p0 := range view.heardIssues {
		if view.showsIssue(key, p0) {
			h.markDirtyLocked(g, view, now, deliveryMarkEvent)
			break
		}
	}
	for session, title := range view.heardSessions {
		if view.showsSessionRetitled(session, title) {
			h.markDirtyLocked(g, view, now, deliveryMarkEvent)
			break
		}
	}
	view.reading, view.heardIssues, view.heardSessions = false, nil, nil
}

func (view *deliveryView) showsIssue(key string, p0 bool) bool {
	_, named := view.issues[key]
	_, ancestor := view.ancestors[key]
	return named || ancestor || (p0 && view.spec.classes().unownedP0)
}

func (view *deliveryView) showsProject(project string) bool {
	for key := range view.issues {
		if LegionProjectOf(key) == project {
			return true
		}
	}
	return false
}

func (view *deliveryView) showsSessionRetitled(session, title string) bool {
	shown, ok := view.sessions[session]
	return ok && shown != title
}
