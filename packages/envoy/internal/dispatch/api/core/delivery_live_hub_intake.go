package core

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pglisten"
)

const (
	hubReadRetry      = time.Second
	legionLookUpLimit = 2 * time.Second
)

type hubInbox struct {
	mu       sync.Mutex
	heard    hubHeard
	filled   chan struct{}
	retrying map[*bool]struct{}
}

type hubHeard struct {
	connected, events, changes bool
	states, runs               map[string]struct{}
}

func (b *hubInbox) put(add func(*hubHeard)) {
	b.mu.Lock()
	add(&b.heard)
	b.mu.Unlock()
	Signal(b.filled)
}

func (b *hubInbox) retry(clock HubClock, read *bool) bool {
	if !b.firstToRetry(read) {
		return false
	}
	clock.At(clock.Now().Add(hubReadRetry), func() {
		b.put(func(*hubHeard) {
			delete(b.retrying, read)
			*read = true
		})
	})
	return true
}

func (b *hubInbox) firstToRetry(read *bool) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, waits := b.retrying[read]; waits {
		return false
	}
	if b.retrying == nil {
		b.retrying = map[*bool]struct{}{}
	}
	b.retrying[read] = struct{}{}
	return true
}

func (b *hubInbox) take() hubHeard {
	b.mu.Lock()
	defer b.mu.Unlock()
	heard := b.heard
	b.heard = hubHeard{}
	return heard
}

func (h *DeliveryHub) Listen(notices *pglisten.Hub) {
	tell := func(add func(*hubHeard)) {
		if inbox := h.inbox.Load(); inbox != nil {
			inbox.put(add)
		}
	}
	signalled := func(signals *map[string]struct{}, payload string) {
		if *signals == nil {
			*signals = map[string]struct{}{}
		}
		(*signals)[payload] = struct{}{}
	}
	notices.Handle(events.EventsChannel, func(string) { tell(func(heard *hubHeard) { heard.events = true }) })
	notices.Handle(delivery.ChangesChannel, func(string) { tell(func(heard *hubHeard) { heard.changes = true }) })
	notices.Handle(legion.StateChannel, func(payload string) { tell(func(heard *hubHeard) { signalled(&heard.states, payload) }) })
	notices.Handle(workflowstore.RunsChannel, func(payload string) { tell(func(heard *hubHeard) { signalled(&heard.runs, payload) }) })
	notices.OnConnected(func() { tell(func(heard *hubHeard) { heard.connected = true }) })
}

func (h *DeliveryHub) hear(g *hubGeneration, heard hubHeard) {
	if len(heard.states)+len(heard.runs) > 0 && h.showsView(g) {
		h.markLegion(g, slices.Collect(maps.Keys(heard.states)), slices.Collect(maps.Keys(heard.runs)))
	}
	if heard.connected {
		h.dirtyAll(g, deliveryMarkConnected)
	}
	if heard.events || heard.connected {
		h.readEvents(g)
	}
	if heard.changes || heard.connected {
		h.catchUp(g)
	}
	if heard.connected {
		h.hooks.note(deliveryHubNote{what: "connected"})
	}
}

func (h *DeliveryHub) showsView(g *hubGeneration) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(g.views) > 0
}

func (h *DeliveryHub) markLegion(g *hubGeneration, states, runs []string) {
	ctx, cancel := context.WithTimeout(g.readContext(), legionLookUpLimit)
	defer cancel()
	pool := h.Server.Deps.Store.Pool
	projects, everyProject, err := legion.ProjectsOfSignals(ctx, pool, states)
	var issues []string
	if err == nil {
		issues, err = workflowstore.IssuesOfSignals(ctx, pool, runs)
	}
	if err != nil {
		if g.ctx.Err() == nil {
			slog.Warn("dispatch: delivery live hub could not read whose Legion state changed; rereading every open Legion view", "error", err)
			h.dirtyAll(g, deliveryMarkRetry)
		}
		return
	}
	now := h.Clock.Now()
	h.mu.Lock()
	for _, view := range g.views {
		if everyProject || slices.Contains(projects, view.spec.project) {
			h.markDirtyLocked(g, view, now, deliveryMarkLegionState)
		}
		if view.spec.issue != "" && slices.Contains(issues, view.spec.issue) {
			h.markDirtyLocked(g, view, now, deliveryMarkLegionRun)
		}
	}
	h.mu.Unlock()
	for _, project := range projects {
		h.hooks.note(deliveryHubNote{what: "notified", channel: legion.StateChannel, payload: project})
	}
	if everyProject {
		h.hooks.note(deliveryHubNote{what: "notified", channel: legion.StateChannel})
	}
	for _, issue := range issues {
		h.hooks.note(deliveryHubNote{what: "notified", channel: workflowstore.RunsChannel, payload: issue})
	}
}

func (h *DeliveryHub) retryRead(g *hubGeneration, failed string, err error, read *bool) {
	if g.ctx.Err() == nil && g.inbox.retry(h.Clock, read) {
		slog.Warn(failed, "error", err)
	}
}

func (h *DeliveryHub) intake(g *hubGeneration) {
	if !h.untilRead(g, h.readChangeCursor) || !h.untilRead(g, h.seedEvents) {
		return
	}
	close(g.ready)
	for {
		select {
		case <-g.ctx.Done():
			return
		case <-g.inbox.filled:
			ended := g.hooks.beforeHear()
			h.hear(g, g.inbox.take())
			ended()
		}
	}
}

func (h *DeliveryHub) untilRead(g *hubGeneration, read func(*hubGeneration) bool) bool {
	polls := h.Server.PollClock()
	for attempt := 1; !read(g); attempt++ {
		if polls.Sleep(g.ctx, pglisten.RedialBackoff(attempt)) != nil {
			return false
		}
	}
	return true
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
	if err := h.catchUpChanges(g); err != nil {
		h.retryRead(g, "dispatch: delivery live hub could not read the delivery changes; retrying", err, &g.inbox.heard.changes)
	}
}

func (h *DeliveryHub) catchUpChanges(g *hubGeneration) error {
	ctx, pool := g.readContext(), h.Server.Deps.Store.Pool
	_, refused, err := h.Server.DeliveryChanges.Move(ctx)
	if err != nil {
		return err
	}
	var waiting []delivery.WaitingChange
	if refused {
		if waiting, err = delivery.WaitingChanges(ctx, pool); err != nil {
			return err
		}
	}
	h.markWaiting(g, waiting)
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

func (h *DeliveryHub) dirtyAllLocked(g *hubGeneration, now time.Time, mark string) {
	for _, view := range g.views {
		h.markDirtyLocked(g, view, now, mark)
	}
}

func (h *DeliveryHub) markChangesLocked(g *hubGeneration, changes []delivery.Change, now time.Time) {
	for _, change := range changes {
		for _, view := range g.views {
			if change.Seq > max(view.seq, view.readingSeq) && view.touchedBy(change) {
				h.markDirtyLocked(g, view, now, change.Kind)
			}
		}
	}
}

func (h *DeliveryHub) markWaiting(g *hubGeneration, waiting []delivery.WaitingChange) {
	now := h.Clock.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	marked := make(map[int64]struct{}, len(waiting))
	for _, change := range waiting {
		marked[change.ID] = struct{}{}
		if _, done := g.waiting[change.ID]; done {
			continue
		}
		for _, view := range g.views {
			if view.touchedBy(change.Change) {
				h.markDirtyLocked(g, view, now, change.Kind)
			}
		}
	}
	g.waiting = marked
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

func (view *deliveryView) touchedBy(change delivery.Change) bool {
	return change.Kind == delivery.ChangeKindIssueFacts && view.spec.kind == LegionBoardView && view.spec.project == change.Repo
}
