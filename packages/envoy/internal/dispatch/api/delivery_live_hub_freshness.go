package api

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

func (h *deliveryHub) applyFreshness(g *hubGeneration, payload string) {
	var row deliveryFreshnessRow
	if err := json.Unmarshal([]byte(payload), &row); err != nil {
		slog.Warn("dispatch: delivery live hub could not read a freshness notification", "error", err)
		return
	}
	now := h.clock.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.hearFreshnessLocked(g, row, now)
}

func (h *deliveryHub) readFreshness(g *hubGeneration) {
	h.mu.Lock()
	heard := g.heard
	h.mu.Unlock()
	settings, err := delivery.GetSettings(g.readContext(), h.server.deps.Store.Pool)
	if errors.Is(err, delivery.ErrNoSettings) {
		return
	}
	if err != nil {
		if g.ctx.Err() == nil {
			slog.Warn("dispatch: delivery live hub could not read the freshness row; retrying", "error", err)
			time.AfterFunc(time.Second, func() { signal(g.wakeFreshness) })
		}
		return
	}
	now := h.clock.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	if g.heard != heard {
		return
	}
	h.hearFreshnessLocked(g, deliveryFreshnessRow{
		LastEventAt: settings.LastEventAt, LastReconcileAt: settings.LastReconcileAt, LastError: freshnessError(settings.LastError),
	}, now)
}

func (h *deliveryHub) hearFreshnessLocked(g *hubGeneration, row deliveryFreshnessRow, now time.Time) {
	if row.LastError != nil && !equalStringPointers(row.LastError, g.fresh.lastError) {
		slog.Warn("dispatch: delivery reconcile error", "error", *row.LastError)
	}
	g.fresh.lastEventAt, g.fresh.lastReconcileAt, g.fresh.lastError = row.LastEventAt, row.LastReconcileAt, row.LastError
	g.heard++
	h.judgeLocked(g, now)
	signal(g.wakeWork)
}

func (g *hubGeneration) verdictLocked(now time.Time) deliveryFreshnessVerdict {
	stale := []string{}
	if last := g.fresh.lastReconcileAt; last != nil && now.Sub(*last) > deliveryStaleAfter {
		stale = append(stale, deliveryReconciledSources...)
	}
	return deliveryFreshnessVerdict{lastError: g.fresh.lastError, stale: stale, unfetchable: g.fresh.unfetchable}
}

func freshnessVerdictEqual(a, b deliveryFreshnessVerdict) bool {
	return a.unfetchable == b.unfetchable && slices.Equal(a.stale, b.stale) &&
		equalStringPointers(a.lastError, b.lastError)
}

func verdictForFreshness(fresh delivery.DeliveryFreshnessView, now time.Time) deliveryFreshnessVerdict {
	stale := []string{}
	if last := fresh.LastReconcileAt; last != nil && now.Sub(*last) > deliveryStaleAfter {
		stale = append(stale, deliveryReconciledSources...)
	}
	return deliveryFreshnessVerdict{
		lastError:   freshnessError(fresh.LastError),
		stale:       stale,
		unfetchable: fresh.UnfetchableCount,
	}
}

func (h *deliveryHub) judgeLocked(g *hubGeneration, now time.Time) {
	if !g.known {
		return
	}
	verdict := g.verdictLocked(now)
	if freshnessVerdictEqual(verdict, g.sent) {
		return
	}
	g.sent = verdict
	frame := g.freshnessFrameLocked(verdict)
	for _, subs := range g.conns {
		for _, sub := range subs {
			if callerIsRestricted(sub.caller) {
				continue
			}
			h.sendForViewer(sub, frame)
			break
		}
	}
}

func (h *deliveryHub) sendScopedFreshnessLocked(g *hubGeneration, view *deliveryView, now time.Time) {
	verdict := g.verdictLocked(now)
	verdict.unfetchable = view.unfetchable
	frame := g.freshnessFrameLocked(verdict)
	sent := make(map[deliveryLiveConn]struct{}, len(view.subs))
	for sub := range view.subs {
		if callerIsRestricted(sub.caller) {
			continue
		}
		if _, already := sent[sub.conn]; already {
			continue
		}
		sent[sub.conn] = struct{}{}
		h.sendForViewer(sub, frame)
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
