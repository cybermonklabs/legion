package core

import (
	"encoding/json"
	"log/slog"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/pglisten"
)

func (h *DeliveryHub) intake(g *hubGeneration) {
	var feed RelaySubscription
	var held, open bool
	defer func() {
		if held {
			feed.Cancel()
		}
	}()
	polls := h.Server.PollClock()
	for attempt := 1; !h.readChangeCursor(g); attempt++ {
		if polls.Sleep(g.ctx, pglisten.RedialBackoff(attempt)) != nil {
			return
		}
	}
	close(g.ready)
	for {
		var events <-chan RelayedEvent
		if open {
			events = feed.Events
		}
		select {
		case <-g.ctx.Done():
			return
		case taken := <-g.feeds:
			if held {
				feed.Cancel()
			}
			feed, held, open = taken.feed, true, true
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

type hubEventFeed struct {
	feed RelaySubscription
	p0   map[string]struct{}
}

func (h *DeliveryHub) seedEvents(g *hubGeneration) {
	h.running.Go(func() {
		polls := h.Server.PollClock()
		for attempt := 1; ; attempt++ {
			feed, err := h.Server.EventRelay.Subscribe(g.readContext(), deliveryHubFeedBuffer)
			var p0 map[string]struct{}
			if err == nil {
				if p0, err = delivery.OpenP0Keys(g.readContext(), h.Server.Deps.Store.Pool); err != nil {
					feed.Cancel()
				}
			}
			if err == nil {
				h.note(deliveryHubNote{what: "feed ready", eventID: feed.Head})
				select {
				case g.feeds <- hubEventFeed{feed: feed, p0: p0}:
				case <-g.ctx.Done():
					feed.Cancel()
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

func (h *DeliveryHub) applyFeed(g *hubGeneration, taken hubEventFeed) {
	now := h.Clock.Now()
	h.mu.Lock()
	g.p0, g.p0Heard = taken.p0, nil
	h.dirtyAllLocked(g, now, deliveryMarkFeed)
	h.mu.Unlock()
	h.note(deliveryHubNote{what: "events seeded", eventID: taken.feed.Head})
}

func (h *DeliveryHub) readChangeCursor(g *hubGeneration) bool {
	checked := h.Clock.Now()
	head, err := delivery.ChangesHead(g.readContext(), h.Server.Deps.Store.Pool)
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

func (h *DeliveryHub) catchUp(g *hubGeneration) {
	if err := h.catchUpChanges(g); err != nil && g.ctx.Err() == nil {
		slog.Warn("dispatch: delivery live hub could not read the delivery changes; retrying", "error", err)
		time.AfterFunc(EventRelayRetry, func() { Signal(g.wakeChanges) })
	}
}

func (h *DeliveryHub) catchUpChanges(g *hubGeneration) error {
	ctx, pool := g.readContext(), h.Server.Deps.Store.Pool
	if _, err := delivery.DrainPending(ctx, pool); err != nil {
		return err
	}
	for {
		h.mu.Lock()
		cursor := g.change
		h.mu.Unlock()
		checked := h.Clock.Now()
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
			now := h.Clock.Now()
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
		now := h.Clock.Now()
		h.mu.Lock()
		h.markChangesLocked(g, changes, now)
		g.change = g.change.Through(changes, deliveryLivePage, checked)
		h.mu.Unlock()
		if len(changes) < deliveryLivePage {
			return nil
		}
	}
}

func (h *DeliveryHub) receive(g *hubGeneration, event model.Event) {
	now := h.Clock.Now()
	h.mu.Lock()
	h.applyEventLocked(g, event, now)
	h.mu.Unlock()
	if event.Type == "project.access_changed" {
		h.recheckLegionViews(g)
	}
	h.note(deliveryHubNote{what: "event", eventID: event.ID})
}

func (h *DeliveryHub) applyEventLocked(g *hubGeneration, event model.Event, now time.Time) {
	var issueKey string
	if event.IssueKey != nil {
		issueKey = *event.IssueKey
	}
	switch event.Type {
	case "issue.created", "issue.updated", "issue.closed":
		var issue issueEventP0
		payload, _ := event.Payload.(json.RawMessage)
		key := issueKey
		if err := json.Unmarshal(payload, &issue); err == nil && issue.Key != "" {
			key = issue.Key
		}
		_, before := g.p0[key]
		after, decided := issue.openP0()
		if !decided {
			after = before
		}
		if after {
			g.p0[key] = struct{}{}
		} else {
			delete(g.p0, key)
		}
		if decided && g.p0Heard != nil {
			g.p0Heard[key] = after
		}
		h.dirtyIssueLocked(g, key, before || after, now)
	case "issue.claimed", "issue.released":
		_, p0 := g.p0[issueKey]
		h.dirtyIssueLocked(g, issueKey, p0, now)
	case "architecture.synced":
		h.dirtyAllLocked(g, now, deliveryMarkEvent)
	case "project.access_changed":
		var access model.ProjectAccessEventPayload
		payload, _ := event.Payload.(json.RawMessage)
		if err := json.Unmarshal(payload, &access); err == nil && access.Change != model.AccessSlackChannelsChanged {
			h.dirtyLegionProjectLocked(g, access.Project, now, deliveryMarkEvent)
			h.dirtyBoardsShowingLocked(g, access.Project, now)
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

type issueEventP0 struct {
	Key              string          `json:"key"`
	Status           string          `json:"status"`
	Priority         *int            `json:"priority"`
	ResolvedPriority json.RawMessage `json:"resolved_priority"`
}

func (issue issueEventP0) openP0() (p0, decided bool) {
	switch {
	case issue.Status == "done":
		return false, true
	case issue.ResolvedPriority != nil:
		var resolved *int
		if err := json.Unmarshal(issue.ResolvedPriority, &resolved); err != nil {
			return false, false
		}
		return isPriorityZero(resolved), true
	case issue.Priority != nil:
		return *issue.Priority == 0, true
	default:
		return false, false
	}
}

func (g *hubGeneration) installP0Locked(open map[string]struct{}) {
	if g.p0Heard == nil {
		return
	}
	for key, p0 := range g.p0Heard {
		if p0 {
			open[key] = struct{}{}
		} else {
			delete(open, key)
		}
	}
	g.p0 = open
}

func (h *DeliveryHub) dirtyIssueLocked(g *hubGeneration, key string, p0 bool, now time.Time) {
	for _, view := range g.views {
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

func (h *DeliveryHub) dirtyAllLocked(g *hubGeneration, now time.Time, mark string) {
	for _, view := range g.views {
		h.markDirtyLocked(g, view, now, mark)
	}
}

func (h *DeliveryHub) markChangesLocked(g *hubGeneration, changes []delivery.Change, now time.Time) {
	for _, change := range changes {
		for _, view := range g.views {
			if change.Seq > max(view.seq, view.readingSeq) && view.touchedBy(change, now) {
				h.markDirtyLocked(g, view, now, change.Kind)
			}
		}
	}
}

func (h *DeliveryHub) markDirtyLocked(g *hubGeneration, view *deliveryView, now time.Time, mark string) {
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
	Signal(g.wakeWork)
}

func (view *deliveryView) countMark(mark string) {
	if view.marks == nil {
		view.marks = map[string]int{}
	}
	view.marks[mark]++
}

func (view *deliveryView) touchedBy(change delivery.Change, now time.Time) bool {
	switch change.Kind {
	case delivery.ChangeKindIssueFacts:
		return view.spec.kind == LegionBoardView && view.spec.project == change.Repo
	case delivery.ChangeKindIssueFilings:
		return false
	default:
		return view.spec.classes().reads == viewReadsDelivery && view.touchedByDeliveryRow(change, now)
	}
}

func (view *deliveryView) touchedByDeliveryRow(change delivery.Change, now time.Time) bool {
	var times []time.Time
	for _, t := range []*time.Time{change.TOld, change.TNew} {
		if t != nil {
			times = append(times, *t)
		}
	}
	from, to := view.window(now)
	some := func(in func(time.Time) bool) bool { return slices.ContainsFunc(times, in) }
	atOrAfterFrom := func(t time.Time) bool { return !t.Before(from) }
	switch change.Kind {
	case delivery.ChangeKindSessionGroup, delivery.ChangeKindSettings:
		return true
	case delivery.ChangeKindPullRequest:
		switch view.spec.kind {
		case deliveryLiveTimeline, deliveryLiveMeasures:
			return len(times) == 0 || some(func(t time.Time) bool { return t.Before(to) })
		default:
			return some(atOrAfterFrom)
		}
	case delivery.ChangeKindRun, delivery.ChangeKindRunJob:
		switch change.RunKind {
		case string(delivery.DeliveryRunKindPRChecks):
			return view.spec.kind == deliveryLivePipeline && (len(times) == 0 || some(atOrAfterFrom))
		case string(delivery.DeliveryRunKindDeploy):
			switch view.spec.kind {
			case deliveryLiveTimeline, deliveryLiveMeasures:
				return true
			default:
				return len(times) == 0 || some(atOrAfterFrom)
			}
		}
	}
	return true
}

func (view *deliveryView) window(now time.Time) (from, to time.Time) {
	switch {
	case view.spec.kind == deliveryLivePipeline:
		at := now
		if view.spec.at != nil {
			at = *view.spec.at
		} else if !view.at.IsZero() {
			at = view.at
		}
		return measures.WindowStart(at), time.Time{}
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
