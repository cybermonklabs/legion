package core

import (
	"context"
	"log/slog"
)

func (h *DeliveryHub) followAccess(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-h.Server.AccessWake:
			h.note(deliveryHubNote{what: "access check begin"})
			h.recheckLegionViews()
			h.note(deliveryHubNote{what: "access checked"})
		}
	}
}

func (h *DeliveryHub) recheckLegionViews() {
	h.mu.Lock()
	g := h.generation
	var views []*deliveryView
	if g != nil {
		for _, view := range g.views {
			if LegionLiveView(view.spec.kind) {
				views = append(views, view)
			}
		}
	}
	h.mu.Unlock()
	if len(views) == 0 {
		return
	}
	if _, err := h.holdLegionSubs(g, views...); err != nil {
		if g.ctx.Err() == nil {
			slog.Warn("dispatch: delivery live hub could not check the Legion views' subscribers; each view checks its own at its next read", "error", err)
		}
		h.dirtyLegionViews(g)
	}
}
