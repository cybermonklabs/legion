package core

import (
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const unseenDeliveryError = "The last delivery reconcile failed."

// DeliveryErrorFor is lastError, the delivery settings' last error, as viewer reads it. Its words can
// name any project's issue, so a viewer who does not see every project learns only that there is one.
func DeliveryErrorFor(viewer model.Viewer, lastError *string) *string {
	if lastError == nil || access.SeesEveryRow(viewer) {
		return lastError
	}
	return new(unseenDeliveryError)
}

type deliveryFreshnessRow struct {
	LastEventAt     *time.Time `json:"last_event_at"`
	LastReconcileAt *time.Time `json:"last_reconcile_at"`
	LastError       *string    `json:"last_error"`
}

func (h *DeliveryHub) applyFreshness(g *hubGeneration, payload string) {
	var row deliveryFreshnessRow
	if err := json.Unmarshal([]byte(payload), &row); err != nil {
		slog.Warn("dispatch: delivery live hub could not read a freshness notification", "error", err)
		return
	}
	if row.LastError != nil {
		Signal(g.wakeFreshness)
		return
	}
	now := h.Clock.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.hearFreshnessLocked(g, row, now)
}

func (h *DeliveryHub) readFreshness(g *hubGeneration) {
	h.mu.Lock()
	heard := g.heard
	h.mu.Unlock()
	settings, err := delivery.GetSettings(g.readContext(), h.Server.Deps.Store.Pool)
	if errors.Is(err, delivery.ErrNoSettings) {
		return
	}
	if err != nil {
		if g.ctx.Err() == nil {
			slog.Warn("dispatch: delivery live hub could not read the freshness row; retrying", "error", err)
			if g.freshnessRetry.CompareAndSwap(false, true) {
				h.Clock.At(h.Clock.Now().Add(time.Second), func() {
					g.freshnessRetry.Store(false)
					Signal(g.wakeFreshness)
				})
			}
		}
		return
	}
	now := h.Clock.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	if g.heard != heard {
		return
	}
	h.hearFreshnessLocked(g, deliveryFreshnessRow{
		LastEventAt: settings.LastEventAt, LastReconcileAt: settings.LastReconcileAt, LastError: settings.LastError,
	}, now)
}

func (h *DeliveryHub) hearFreshnessLocked(g *hubGeneration, row deliveryFreshnessRow, now time.Time) {
	g.fresh.lastEventAt, g.fresh.lastReconcileAt, g.fresh.lastError = row.LastEventAt, row.LastReconcileAt, row.LastError
	g.heard++
	h.judgeLocked(g, now)
	Signal(g.wakeWork)
}

func (g *hubGeneration) verdictLocked(now time.Time) deliveryFreshnessVerdict {
	stale := []string{}
	if last := g.fresh.lastReconcileAt; last != nil && now.Sub(*last) > deliveryStaleAfter {
		stale = append(stale, deliveryReconciledSources...)
	}
	return deliveryFreshnessVerdict{lastError: g.fresh.lastError, stale: stale, unfetchable: g.fresh.unfetchable}
}

func (h *DeliveryHub) judgeLocked(g *hubGeneration, now time.Time) {
	if !g.known {
		return
	}
	verdict := g.verdictLocked(now)
	if verdict.unfetchable == g.sent.unfetchable && slices.Equal(verdict.stale, g.sent.stale) &&
		EqualStringPointers(verdict.lastError, g.sent.lastError) {
		return
	}
	g.sent = verdict
	frame := g.freshnessFrameLocked(verdict)
	for conn := range g.conns {
		conn.Send(frame)
	}
}

func (g *hubGeneration) freshnessFrameLocked(verdict deliveryFreshnessVerdict) DeliveryLiveFreshness {
	return DeliveryLiveFreshness{
		Type: "freshness",
		Freshness: delivery.DeliveryFreshnessView{
			LastEventAt: g.fresh.lastEventAt, LastReconcileAt: g.fresh.lastReconcileAt,
			LastError: verdict.lastError, UnfetchableCount: verdict.unfetchable,
		},
		Stale: verdict.stale,
	}
}
