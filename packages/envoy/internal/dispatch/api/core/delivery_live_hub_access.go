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
			h.hooks.note(deliveryHubNote{what: "access check begin"})
			h.recheckViews()
			h.hooks.note(deliveryHubNote{what: "access checked"})
		}
	}
}

func (h *DeliveryHub) recheckViews() {
	h.mu.Lock()
	g := h.generation
	var views []*deliveryView
	if g != nil {
		for _, view := range g.views {
			views = append(views, view)
		}
	}
	h.mu.Unlock()
	if len(views) == 0 {
		return
	}
	if err := h.holdSubs(g, views...); err != nil {
		if g.ctx.Err() == nil {
			slog.Warn("dispatch: delivery live hub could not check the live views' subscribers; each view checks its own at its next read", "error", err)
		}
		now := h.Clock.Now()
		h.mu.Lock()
		h.dirtyAllLocked(g, now, deliveryMarkConnected)
		h.mu.Unlock()
	}
}
