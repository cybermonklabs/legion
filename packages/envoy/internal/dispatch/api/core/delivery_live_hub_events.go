package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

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
	log, err := h.eventLogStart(g.readContext())
	if err != nil {
		if g.ctx.Err() == nil {
			slog.Warn("dispatch: delivery live hub could not read where the event log stands; retrying", "error", err)
		}
		return false
	}
	h.mu.Lock()
	g.log = log
	h.mu.Unlock()
	newest, _ := log.taken.Newest()
	h.hooks.note(deliveryHubNote{what: "events seeded", eventID: newest})
	return true
}

func (h *DeliveryHub) eventLogStart(ctx context.Context) (hubEventLog, error) {
	pool, horizon := h.Server.Deps.Store.Pool, h.Server.Horizon()
	var log hubEventLog
	began, err := events.EventLogIdentity(ctx, pool)
	if err != nil {
		return log, fmt.Errorf("read which event log stands before its start is read: %w", err)
	}
	floor, err := h.Server.EventMarks.LiveReadFloor(ctx, horizon, h.Server.BootMark)
	if err != nil {
		return log, err
	}
	rows, err := pool.Query(ctx, `select id, created_at from events where id > $1 order by id`, floor)
	if err != nil {
		return log, fmt.Errorf("read the events above %d: %w", floor, err)
	}
	var id int64
	var at time.Time
	if _, err := pgx.ForEachRow(rows, []any{&id, &at}, func() error { log.taken.Take(id, at); return nil }); err != nil {
		return log, fmt.Errorf("read the events above %d: %w", floor, err)
	}
	if len(log.taken.IDs()) == 0 {
		if id, at, err = events.LastEventThrough(ctx, pool, floor); err != nil {
			return log, fmt.Errorf("read the newest event through %d: %w", floor, err)
		}
		log.taken.Reached(id, at)
	}
	if _, err := horizon.Safe(ctx); err != nil {
		return log, err
	}
	ended, err := events.EventLogIdentity(ctx, pool)
	if err != nil {
		return log, fmt.Errorf("read which event log stands after its start was read: %w", err)
	}
	if ended != began {
		return log, errors.New("the event log was reset while its start was read")
	}
	log.passTo(floor)
	return log, nil
}

func (h *DeliveryHub) readEvents(g *hubGeneration) {
	if err := h.takeEvents(g); err != nil && g.ctx.Err() == nil && g.inbox.retryEvents(h.Clock) {
		slog.Warn("dispatch: delivery live hub could not read the event log; retrying", "error", err)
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
	if !h.untilSeeded(g) {
		return
	}
	now := h.Clock.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dirtyAllLocked(g, now, deliveryMarkEventsReset)
}

func (h *DeliveryHub) eventPage(ctx context.Context, log *hubEventLog) ([]model.Event, error) {
	newest, newestAt := log.taken.Newest()
	rows, err := h.Server.Deps.Store.Pool.Query(ctx, `
		select id, created_at, type, issue_key, case when type = 'project.access_changed' then payload end
		from events
		where id > $1 and id not in (select unnest($2::bigint[]))
		  and ($3::bigint = 0 or exists (select from events newest where newest.id = $3 and newest.created_at = $4))
		order by id
		limit $5
	`, log.position, log.taken.IDs(), newest, newestAt, deliveryLivePage)
	if err != nil {
		return nil, fmt.Errorf("read the events above %d: %w", log.position, err)
	}
	page, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Event, error) {
		var event model.Event
		var payload []byte
		err := row.Scan(&event.ID, &event.CreatedAt, &event.Type, &event.IssueKey, &payload)
		event.Payload = json.RawMessage(payload)
		return event, err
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

func (h *DeliveryHub) applyEventLocked(g *hubGeneration, event model.Event, now time.Time) {
	switch event.Type {
	case "issue.created", "issue.updated", "issue.closed", "issue.claimed", "issue.released":
		if event.IssueKey != nil {
			h.dirtyIssueLocked(g, *event.IssueKey, now)
		}
	case "project.access_changed":
		var access model.ProjectAccessEventPayload
		payload, _ := event.Payload.(json.RawMessage)
		if err := json.Unmarshal(payload, &access); err == nil && access.Change == model.AccessVisibilityChanged {
			h.dirtyLegionProjectLocked(g, access.Project, now, deliveryMarkEvent)
			h.dirtyBoardsShowingLocked(g, access.Project, now)
		}
	}
	if event.IssueKey != nil && workflowstore.TellsOfRun(event.Type) {
		for _, view := range g.views {
			if view.spec.issue == *event.IssueKey {
				h.markDirtyLocked(g, view, now, deliveryMarkLegionRun)
			}
		}
	}
}

func (h *DeliveryHub) dirtyIssueLocked(g *hubGeneration, key string, now time.Time) {
	for _, view := range g.views {
		if view.showsIssue(key) {
			h.markDirtyLocked(g, view, now, deliveryMarkEvent)
		}
		if view.reading {
			if view.heardIssues == nil {
				view.heardIssues = map[string]struct{}{}
			}
			view.heardIssues[key] = struct{}{}
		}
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
	for key := range view.heardIssues {
		if view.showsIssue(key) {
			h.markDirtyLocked(g, view, now, deliveryMarkEvent)
			break
		}
	}
	view.reading, view.heardIssues = false, nil
}

func (view *deliveryView) showsIssue(key string) bool {
	_, named := view.issues[key]
	_, ancestor := view.ancestors[key]
	return named || ancestor
}

func (view *deliveryView) showsProject(project string) bool {
	for key := range view.issues {
		if LegionProjectOf(key) == project {
			return true
		}
	}
	return false
}
