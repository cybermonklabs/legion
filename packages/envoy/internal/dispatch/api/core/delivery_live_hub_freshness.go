package core

import (
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

const unseenDeliveryError = "The last delivery reconcile failed."

// SeenDeliveryError is the delivery settings' last error as a reader is shown it. Its words can name any
// project's issue, so a reader who does not see every project learns only that there is one.
func SeenDeliveryError(missesProject bool, lastError *string) *string {
	if !missesProject || lastError == nil {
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
	h.judgeLocked(g, now, false)
	Signal(g.wakeWork)
}

func (g *hubGeneration) verdictLocked(now time.Time) deliveryFreshnessVerdict {
	stale := []string{}
	if last := g.fresh.lastReconcileAt; last != nil && now.Sub(*last) > deliveryStaleAfter {
		stale = append(stale, deliveryReconciledSources...)
	}
	return deliveryFreshnessVerdict{lastError: g.fresh.lastError, stale: stale, unfetchable: g.fresh.unfetchable}
}

// judge tells the freshness that changed. Where it has the words of an error, each subscriber's sight is
// asked again first; one whose sight is still not the present one is told only that there is an error,
// and the words with its next answer.
func (h *DeliveryHub) judge(g *hubGeneration) {
	for try := 0; ; try++ {
		h.mu.Lock()
		withheld := h.judgeLocked(g, h.Clock.Now(), try == subViewerReads)
		h.mu.Unlock()
		if !withheld {
			return
		}
		h.recheckViews()
	}
}

func (h *DeliveryHub) judgeLocked(g *hubGeneration, now time.Time, unchecked bool) (withheld bool) {
	if !g.known {
		return false
	}
	verdict := g.verdictLocked(now)
	if verdict.unfetchable == g.sent.unfetchable && slices.Equal(verdict.stale, g.sent.stale) &&
		EqualStringPointers(verdict.lastError, g.sent.lastError) {
		return false
	}
	checked := checkedSubs{epoch: h.Server.SocketAccess.Epoch()}
	owed := map[*deliverySub]bool{}
	for _, subs := range g.conns {
		for _, sub := range subs {
			if verdict.lastError != nil && sub.checksSight() && sub.epoch != checked.epoch {
				owed[sub] = true
			}
		}
	}
	if len(owed) > 0 && !unchecked {
		return true
	}
	g.sent = verdict
	for conn, subs := range g.conns {
		misses := g.missesLocked(conn)
		for _, sub := range subs {
			if owed[sub] {
				misses, sub.needsVerdict = true, true
				h.markDirtyLocked(g, sub.view, now, deliveryCauseSubscribe)
			}
		}
		conn.Send(g.freshnessFrameLocked(verdict, misses))
	}
	return false
}

// missesLocked reports whether the reader behind conn misses a project. The answer of one view of the
// deliveries is exact, and the rest only say that some project is private.
func (g *hubGeneration) missesLocked(conn deliveryLiveConn) bool {
	for _, sub := range g.conns[conn] {
		if !sub.view.missesProject {
			return false
		}
	}
	return true
}

func (g *hubGeneration) freshnessFrameLocked(verdict deliveryFreshnessVerdict, missesProject bool) DeliveryLiveFreshness {
	return DeliveryLiveFreshness{
		Type: "freshness",
		Freshness: delivery.DeliveryFreshnessView{
			LastEventAt: g.fresh.lastEventAt, LastReconcileAt: g.fresh.lastReconcileAt,
			LastError: SeenDeliveryError(missesProject, verdict.lastError), UnfetchableCount: verdict.unfetchable,
		},
		Stale: verdict.stale,
	}
}
