package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/pglisten"
)

type hubInbox struct {
	mu     sync.Mutex
	heard  hubHeard
	filled chan struct{}
}

type hubHeard struct {
	connected, events, changes, freshnessRow bool
	freshness                                *string
	projects, issues                         map[string]struct{}
}

func (b *hubInbox) put(add func(*hubHeard)) {
	b.mu.Lock()
	add(&b.heard)
	b.mu.Unlock()
	signal(b.filled)
}

func (b *hubInbox) take() hubHeard {
	b.mu.Lock()
	defer b.mu.Unlock()
	heard := b.heard
	b.heard = hubHeard{}
	return heard
}

func (h *deliveryHub) listen(notices *pglisten.Hub) {
	tell := func(add func(*hubHeard)) {
		if inbox := h.inbox.Load(); inbox != nil {
			inbox.put(add)
		}
	}
	named := func(names *map[string]struct{}, name string) {
		if *names == nil {
			*names = map[string]struct{}{}
		}
		(*names)[name] = struct{}{}
	}
	notices.Handle(events.LogChannel, func(string) { tell(func(heard *hubHeard) { heard.events = true }) })
	notices.Handle(delivery.ChangesChannel, func(string) { tell(func(heard *hubHeard) { heard.changes = true }) })
	notices.Handle(deliveryFreshnessChannel, func(row string) { tell(func(heard *hubHeard) { heard.freshness = &row }) })
	notices.Handle(legion.StateChannel, func(project string) { tell(func(heard *hubHeard) { named(&heard.projects, project) }) })
	notices.Handle(workflowstore.RunsChannel, func(issue string) { tell(func(heard *hubHeard) { named(&heard.issues, issue) }) })
	notices.OnConnected(func() { tell(func(heard *hubHeard) { heard.connected = true }) })
}

func (h *deliveryHub) hear(g *hubGeneration, heard hubHeard) {
	for project := range heard.projects {
		h.dirtyLegionProject(g, project)
		h.note(deliveryHubNote{what: "notified", channel: legion.StateChannel, payload: project})
	}
	for issue := range heard.issues {
		h.dirtyLegionIssue(g, issue)
		h.note(deliveryHubNote{what: "notified", channel: workflowstore.RunsChannel, payload: issue})
	}
	if heard.connected {
		h.dirtyLegionViews(g)
	}
	if heard.freshness != nil {
		h.applyFreshness(g, *heard.freshness)
	}
	if heard.freshnessRow || heard.connected {
		h.readFreshness(g)
	}
	if heard.events || heard.connected {
		h.readEvents(g)
	}
	if heard.changes || heard.connected {
		h.catchUp(g)
	}
	if heard.connected {
		h.note(deliveryHubNote{what: "connected"})
	}
}

type hubEventLog struct {
	position int64
	taken    events.Taken
}

func (l *hubEventLog) passTo(safe int64) {
	newest, _ := l.taken.Newest()
	l.position = max(l.position, min(safe, newest))
	l.taken.PassedBy(l.position)
}

func (h *deliveryHub) seedEvents(g *hubGeneration) bool {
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
	h.note(deliveryHubNote{what: "events seeded", eventID: newest})
	return true
}

func (h *deliveryHub) eventLogStart(ctx context.Context) (hubEventLog, map[string]struct{}, error) {
	pool := h.server.deps.Store.Pool
	var log hubEventLog
	floor, err := h.server.firstRelayFloor(ctx)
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
		if id, at, err = lastEventThrough(ctx, pool, floor); err != nil {
			return log, nil, fmt.Errorf("read the newest event through %d: %w", floor, err)
		}
		log.taken.Reached(id, at)
	}
	log.passTo(floor)
	p0, err := delivery.OpenP0Keys(ctx, pool)
	return log, p0, err
}

func (h *deliveryHub) readEvents(g *hubGeneration) {
	if err := h.takeEvents(g); err != nil && g.ctx.Err() == nil {
		slog.Warn("dispatch: delivery live hub could not read the event log; retrying", "error", err)
		time.AfterFunc(eventRelayRetry, func() { g.inbox.put(func(heard *hubHeard) { heard.events = true }) })
	}
}

func (h *deliveryHub) takeEvents(g *hubGeneration) error {
	ctx, horizon := g.readContext(), h.server.horizon()
	for {
		safe := horizon.Proven()
		page, err := h.eventPage(ctx, &g.log)
		if err != nil {
			return err
		}
		if len(page) == 0 {
			reset, err := g.log.taken.LogWasReset(ctx, h.server.deps.Store.Pool)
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
			break
		}
	}
	if len(g.log.taken.IDs()) == 0 {
		return nil
	}
	_, err := horizon.Safe(ctx)
	return err
}

func (h *deliveryHub) restartEvents(g *hubGeneration) {
	newest, _ := g.log.taken.Newest()
	slog.Warn("dispatch: the event log was reset; the delivery live hub forgot its horizon and reads every view again", "newest_taken", newest)
	h.server.resetEventHorizon()
	if !h.untilRead(g, h.seedEvents) {
		return
	}
	now := h.clock.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dirtyAllLocked(g, now, deliveryMarkEventsReset)
}

func (h *deliveryHub) eventPage(ctx context.Context, log *hubEventLog) ([]model.Event, error) {
	newest, newestAt := log.taken.Newest()
	rows, err := h.server.deps.Store.Pool.Query(ctx, `
		select id, created_at, type, issue_key, actor, case when type like 'issue.%' then payload end
		from events
		where id > $1 and id <> all($2::bigint[])
		  and ($3 = 0 or exists (select from events newest where newest.id = $3 and newest.created_at = $4))
		order by id
		limit $5
	`, log.position, log.taken.IDs(), newest, newestAt, deliveryLivePage)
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
