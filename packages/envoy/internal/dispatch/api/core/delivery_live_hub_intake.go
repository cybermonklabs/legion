package core

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/pglisten"
)

func (h *DeliveryHub) Listen(notices *pglisten.Hub) {
	tell := func(add func(*hubHeard)) {
		if inbox := h.inbox.Load(); inbox != nil {
			inbox.Put(add)
		}
	}
	signalled := func(signals *map[string]struct{}, payload string) {
		if *signals == nil {
			*signals = map[string]struct{}{}
		}
		(*signals)[payload] = struct{}{}
	}
	notices.Handle(events.EventsChannel, func(string) { tell(func(heard *hubHeard) { heard.Events = true }) })
	notices.Handle(legion.StateChannel, func(payload string) { tell(func(heard *hubHeard) { signalled(&heard.States, payload) }) })
	notices.Handle(workflowstore.RunsChannel, func(payload string) { tell(func(heard *hubHeard) { signalled(&heard.Runs, payload) }) })
	notices.OnConnected(func() { tell(func(heard *hubHeard) { heard.Connected = true }) })
}

func (h *DeliveryHub) hear(g *hubGeneration, heard hubHeard) {
	if len(heard.States)+len(heard.Runs) > 0 && h.showsView(g) {
		h.markLegion(g, slices.Collect(maps.Keys(heard.States)), slices.Collect(maps.Keys(heard.Runs)))
	}
	if heard.Connected {
		h.dirtyAll(g, deliveryMarkConnected)
	}
	if heard.Events || heard.Connected {
		h.readEvents(g)
	}
	if heard.Connected {
		h.hooks.Note(deliveryHubNote{What: "connected"})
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
		h.hooks.Note(deliveryHubNote{What: "notified", Channel: legion.StateChannel, Payload: project})
	}
	if everyProject {
		h.hooks.Note(deliveryHubNote{What: "notified", Channel: legion.StateChannel})
	}
	for _, issue := range issues {
		h.hooks.Note(deliveryHubNote{What: "notified", Channel: workflowstore.RunsChannel, Payload: issue})
	}
}

func (h *DeliveryHub) intake(g *hubGeneration) {
	if !h.untilSeeded(g) {
		return
	}
	close(g.ready)
	for {
		select {
		case <-g.ctx.Done():
			return
		case <-g.inbox.Filled:
			ended := g.hooks.BeforeHear()
			h.hear(g, g.inbox.Take())
			ended()
		}
	}
}

func (h *DeliveryHub) untilSeeded(g *hubGeneration) bool {
	polls := h.Server.PollClock()
	for attempt := 1; !h.seedEvents(g); attempt++ {
		if polls.Sleep(g.ctx, pglisten.RedialBackoff(attempt)) != nil {
			return false
		}
	}
	return true
}

func (h *DeliveryHub) dirtyAllLocked(g *hubGeneration, now time.Time, mark string) {
	for _, view := range g.views {
		h.markDirtyLocked(g, view, now, mark)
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
