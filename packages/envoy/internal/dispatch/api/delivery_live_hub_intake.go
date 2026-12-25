package api

import (
	"encoding/json"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/pglisten"
)

func (h *deliveryHub) intake(g *hubGeneration) {
	var feed relaySubscription
	var held, open bool
	defer func() {
		if held {
			feed.cancel()
		}
	}()
	polls := h.server.pollClock()
	for attempt := 1; !h.readChangeCursor(g); attempt++ {
		if polls.Sleep(g.ctx, pglisten.RedialBackoff(attempt)) != nil {
			return
		}
	}
	close(g.ready)
	for {
		var events <-chan relayedEvent
		if open {
			events = feed.events
		}
		select {
		case <-g.ctx.Done():
			return
		case taken := <-g.feeds:
			if held {
				feed.cancel()
			}
			feed, held, open = taken, true, true
			h.applyFeed(g, taken)
		case <-g.wakeChanges:
			h.catchUp(g)
		case <-g.connected:
			h.catchUp(g)
			h.dirtyLegionViews(g)
			h.readFreshness(g)
			h.note(deliveryHubNote{what: "connected"})
		case <-g.wakeFreshness:
			h.readFreshness(g)
		case done := <-g.barrier:
			h.catchUp(g)
			close(done)
		case relayed, more := <-events:
			if !more {
				open = false
				h.note(deliveryHubNote{what: "feed closed"})
				h.seedEvents(g)
				continue
			}
			h.receive(g, relayed.Event)
		}
	}
}

func (h *deliveryHub) seedEvents(g *hubGeneration) {
	h.running.Go(func() {
		polls := h.server.pollClock()
		for attempt := 1; ; attempt++ {
			feed, err := h.server.eventRelay.subscribe(g.readContext(), deliveryHubFeedBuffer)
			if err == nil {
				h.note(deliveryHubNote{what: "feed ready", eventID: feed.head})
				select {
				case g.feeds <- feed:
				case <-g.ctx.Done():
					feed.cancel()
				}
				return
			}
			if g.ctx.Err() != nil {
				return
			}
			slog.Warn("dispatch: delivery live hub could not take the live event stream's feed; retrying", "error", err)
			if polls.Sleep(g.ctx, pglisten.RedialBackoff(attempt)) != nil {
				return
			}
		}
	})
}

func (h *deliveryHub) applyFeed(g *hubGeneration, feed relaySubscription) {
	now := h.clock.Now()
	h.mu.Lock()
	h.dirtyAllLocked(g, now, deliveryMarkFeed)
	h.mu.Unlock()
	h.note(deliveryHubNote{what: "events seeded", eventID: feed.head})
}

func (h *deliveryHub) readChangeCursor(g *hubGeneration) bool {
	checked := h.clock.Now()
	head, err := delivery.ChangesHead(g.readContext(), h.server.deps.Store.Pool)
	if err != nil {
		if g.ctx.Err() == nil {
			slog.Warn("dispatch: delivery live hub could not read where the change log stands; retrying", "error", err)
		}
		return false
	}
	head.ReadAt = checked
	h.mu.Lock()
	defer h.mu.Unlock()
	g.change = head
	return true
}

func (h *deliveryHub) catchUp(g *hubGeneration) {
	if err := h.catchUpChanges(g); err != nil && g.ctx.Err() == nil {
		slog.Warn("dispatch: delivery live hub could not read the delivery changes; retrying", "error", err)
		time.AfterFunc(eventRelayRetry, func() { signal(g.wakeChanges) })
	}
}

func (h *deliveryHub) catchUpChanges(g *hubGeneration) error {
	ctx, pool := g.readContext(), h.server.deps.Store.Pool
	for {
		h.mu.Lock()
		cursor := g.change
		h.mu.Unlock()
		checked := h.clock.Now()
		lost, err := delivery.CursorLost(ctx, pool, cursor, checked)
		if err != nil {
			return err
		}
		if lost {
			head, err := delivery.ChangesHead(ctx, pool)
			if err != nil {
				return err
			}
			head.ReadAt = checked
			now := h.clock.Now()
			h.mu.Lock()
			defer h.mu.Unlock()
			g.change = head
			g.epoch++
			h.dirtyAllLocked(g, now, deliveryMarkCursorLost)
			return nil
		}
		changes, err := delivery.ChangesSince(ctx, pool, cursor.Seq, deliveryLivePage)
		if err != nil {
			return err
		}
		now := h.clock.Now()
		h.mu.Lock()
		h.markChangesLocked(g, changes, now)
		g.change = g.change.Through(changes, deliveryLivePage, checked)
		h.mu.Unlock()
		if len(changes) < deliveryLivePage {
			return nil
		}
	}
}

func (h *deliveryHub) receive(g *hubGeneration, event model.Event) {
	now := h.clock.Now()
	h.mu.Lock()
	h.applyEventLocked(g, event, now)
	h.mu.Unlock()
	h.note(deliveryHubNote{what: "event", eventID: event.ID})
}

func (h *deliveryHub) applyEventLocked(g *hubGeneration, event model.Event, now time.Time) {
	var issueKey string
	if event.IssueKey != nil {
		issueKey = *event.IssueKey
	}
	switch event.Type {
	case "issue.created", "issue.updated", "issue.closed":
		var issue struct {
			Key string `json:"key"`
		}
		payload, _ := event.Payload.(json.RawMessage)
		key := issueKey
		if err := json.Unmarshal(payload, &issue); err == nil && issue.Key != "" {
			key = issue.Key
		}
		h.dirtyIssueLocked(g, key, now)
	case "issue.claimed", "issue.released":
		h.dirtyIssueLocked(g, issueKey, now)
	case "architecture.synced":
		h.dirtyAllLocked(g, now, deliveryMarkEvent)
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

func (h *deliveryHub) dirtyIssueLocked(g *hubGeneration, key string, now time.Time) {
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

func (h *deliveryHub) recheckHeardLocked(g *hubGeneration, view *deliveryView, now time.Time) {
	for key := range view.heardIssues {
		if view.showsIssue(key) {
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

func (view *deliveryView) showsIssue(key string) bool {
	_, named := view.issues[key]
	_, ancestor := view.ancestors[key]
	return named || ancestor
}

func (view *deliveryView) showsSessionRetitled(session, title string) bool {
	shown, ok := view.sessions[session]
	return ok && shown != title
}

func (h *deliveryHub) dirtyAllLocked(g *hubGeneration, now time.Time, mark string) {
	for _, view := range g.views {
		h.markDirtyLocked(g, view, now, mark)
	}
}

func (h *deliveryHub) markChangesLocked(g *hubGeneration, changes []delivery.Change, now time.Time) {
	for _, change := range changes {
		for _, view := range g.views {
			if change.Seq > max(view.seq, view.readingSeq) && view.touchedBy(change, now) {
				h.markDirtyLocked(g, view, now, change.Kind)
			}
		}
	}
}

func (h *deliveryHub) markDirtyLocked(g *hubGeneration, view *deliveryView, now time.Time, mark string) {
	cause := deliveryCauseChange
	if mark == deliveryCauseSubscribe {
		cause = deliveryCauseSubscribe
	}
	if !view.dirty {
		view.dirty, view.firstDirty, view.cause = true, now, cause
	}
	view.lastDirty = now
	if cause == deliveryCauseSubscribe {
		view.immediate, view.cause = true, cause
	}
	view.countMark(mark)
	signal(g.wakeWork)
}

func (view *deliveryView) countMark(mark string) {
	if view.marks == nil {
		view.marks = map[string]int{}
	}
	view.marks[mark]++
}

func (view *deliveryView) touchedBy(change delivery.Change, now time.Time) bool {
	switch change.Kind {
	case delivery.ChangeKindPullRequest, delivery.ChangeKindRun, delivery.ChangeKindRunJob,
		delivery.ChangeKindSessionGroup, delivery.ChangeKindSettings:
		return view.spec.classes().reads == viewReadsDelivery && view.touchedByDeliveryRow(change, now)
	default:
		return false
	}
}

func (view *deliveryView) touchedByDeliveryRow(change delivery.Change, now time.Time) bool {
	switch change.Kind {
	case delivery.ChangeKindSessionGroup, delivery.ChangeKindSettings:
		return true
	case delivery.ChangeKindPullRequest:
		_, to := view.window(now)
		before := func(t *time.Time) bool { return t != nil && t.Before(to) }
		return (change.TOld == nil && change.TNew == nil) || before(change.TOld) || before(change.TNew)
	case delivery.ChangeKindRun, delivery.ChangeKindRunJob:
		return change.RunKind != string(delivery.DeliveryRunKindPRChecks)
	}
	return true
}

func (view *deliveryView) window(now time.Time) (from, to time.Time) {
	switch {
	case view.spec.preset > 0:
		if view.from.IsZero() {
			return now.Add(-view.spec.days()), now
		}
		return view.from, now
	default:
		return view.spec.from, view.spec.to
	}
}

func (spec deliveryLiveSpec) days() time.Duration {
	return time.Duration(spec.preset) * 24 * time.Hour
}
