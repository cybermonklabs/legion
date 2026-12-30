package core

import (
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type deliveryFreshnessRow struct {
	LastEventAt     *time.Time `json:"last_event_at"`
	LastReconcileAt *time.Time `json:"last_reconcile_at"`
	LastError       *string    `json:"last_error"`
}

const deliveryFreshnessErrorLength = 1000

func freshnessError(lastError *string) *string {
	if lastError == nil {
		return nil
	}
	cut := text.HeadRunes(*lastError, deliveryFreshnessErrorLength)
	if cut == *lastError {
		return lastError
	}
	return &cut
}

func (h *DeliveryHub) applyFreshness(g *hubGeneration, payload string) {
	var row deliveryFreshnessRow
	if err := json.Unmarshal([]byte(payload), &row); err != nil {
		slog.Warn("dispatch: delivery live hub could not read a freshness notification", "error", err)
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
			time.AfterFunc(time.Second, func() { Signal(g.wakeFreshness) })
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
		LastEventAt: settings.LastEventAt, LastReconcileAt: settings.LastReconcileAt, LastError: freshnessError(settings.LastError),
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

func (a deliveryFreshnessVerdict) same(b deliveryFreshnessVerdict) bool {
	return a.unfetchable == b.unfetchable && slices.Equal(a.stale, b.stale) && EqualStringPointers(a.lastError, b.lastError)
}

func (h *DeliveryHub) judgeLocked(g *hubGeneration, now time.Time) {
	if !g.known {
		return
	}
	before := g.sent
	g.sent = g.verdictLocked(now)
	for conn := range g.conns {
		told, heard := g.told[conn]
		if !heard {
			told = &before
		}
		h.tellVerdictLocked(g, conn, told)
	}
}

func (h *DeliveryHub) tellVerdictLocked(g *hubGeneration, conn deliveryLiveConn, told *deliveryFreshnessVerdict) {
	queued, present := queuedDeliveryFrame{hub: h}, true
	var counted *deliveryView
	for _, sub := range g.conns[conn] {
		if isLimited(sub.caller) {
			return
		}
		present = present && !epochEnded(sub.readerEpoch)
		view := sub.view
		if view.spec.reader == nil {
			queued.epoch = sub.readerEpoch
			continue
		}
		queued.scoped, queued.viewer = true, view.spec.readerKey()
		if view.spec.isScopedDelivery() && view.body != nil && !view.staleEpoch() && (counted == nil || view.readOrder > counted.readOrder) {
			counted = view
		}
	}
	if queued.scoped && counted == nil {
		if _, heard := g.told[conn]; !heard {
			g.told[conn] = nil
		}
		return
	}
	frame := g.freshnessFrameLocked(g.sent)
	if counted != nil {
		queued.epoch = counted.bodyEpoch
		frame.Freshness.UnfetchableCount = counted.population().unfetchable
		if !counted.spec.reader.Viewer.EveryProject {
			hideDeliveryFreshness(&frame.Freshness)
		}
	}
	verdict := deliveryFreshnessVerdict{lastError: frame.Freshness.LastError, stale: frame.Stale, unfetchable: frame.Freshness.UnfetchableCount}
	if told != nil && told.same(verdict) {
		return
	}
	if !present {
		g.told[conn] = nil
		return
	}
	g.told[conn] = &verdict
	queued.wire = frame
	queued.sendTo(conn)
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
