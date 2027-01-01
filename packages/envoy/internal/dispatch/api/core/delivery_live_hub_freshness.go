package core

import (
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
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

// SeenDeliveryEventAt is the time of the last GitHub event as a reader is shown it. The event can be of any
// project's repository, so a reader who does not see every project is told no time.
func SeenDeliveryEventAt(missesProject bool, lastEventAt *time.Time) *time.Time {
	if missesProject {
		return nil
	}
	return lastEventAt
}

type deliveryFreshnessRow struct {
	LastEventAt     *time.Time `json:"last_event_at"`
	LastReconcileAt *time.Time `json:"last_reconcile_at"`
	LastError       *string    `json:"last_error"`
}

func (heard *hubHeard) hearFreshness(payload string) {
	var row deliveryFreshnessRow
	if err := json.Unmarshal([]byte(payload), &row); err != nil {
		slog.Warn("dispatch: delivery live hub could not read a freshness notification", "error", err)
		return
	}
	if row.LastError != nil {
		heard.errorFreeRow, heard.freshnessRow = nil, true
		return
	}
	heard.errorFreeRow, heard.freshnessRow = &row, false
}

func (b *hubInbox) holdsErrorFreeRow() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.heard.errorFreeRow != nil
}

func (h *DeliveryHub) applyFreshness(g *hubGeneration, row deliveryFreshnessRow) {
	now := h.Clock.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.hearFreshnessLocked(g, row, now)
}

func (h *DeliveryHub) readFreshness(g *hubGeneration) {
	settings, err := delivery.GetSettings(g.readContext(), h.Server.Deps.Store.Pool)
	if errors.Is(err, delivery.ErrNoSettings) {
		return
	}
	if err != nil {
		h.retryRead(g, "dispatch: delivery live hub could not read the freshness row; retrying", err, func(heard *hubHeard) { heard.freshnessRow = true })
		return
	}
	if g.inbox.holdsErrorFreeRow() {
		return
	}
	h.applyFreshness(g, deliveryFreshnessRow{
		LastEventAt: settings.LastEventAt, LastReconcileAt: settings.LastReconcileAt, LastError: settings.LastError,
	})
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
	return deliveryFreshnessVerdict{lastError: g.fresh.lastError, stale: stale, unfetchable: g.fresh.unfetchable.count}
}

func (h *DeliveryHub) judge(g *hubGeneration) time.Time {
	for try := 0; ; try++ {
		h.mu.Lock()
		now := h.Clock.Now()
		withheld := h.judgeLocked(g, now, try == subViewerReads)
		h.mu.Unlock()
		if !withheld {
			return now
		}
		h.recheckViews()
	}
}

func (h *DeliveryHub) judgeLocked(g *hubGeneration, now time.Time, unchecked bool) (withheld bool) {
	if !g.known {
		return false
	}
	verdict := g.verdictLocked(now)
	if verdict.equal(g.sent) {
		return false
	}
	sameUnseen := verdict.asUnseen(0).equal(g.sent.asUnseen(0))
	epoch := h.Server.SocketAccess.Epoch()
	owed := map[*deliverySub]bool{}
	for _, subs := range g.conns {
		for _, sub := range subs {
			if sub.checksSight() && sub.epoch != epoch {
				owed[sub] = true
			}
		}
	}
	if len(owed) > 0 && !unchecked {
		return true
	}
	g.sent = verdict
	for conn, subs := range g.conns {
		for _, sub := range subs {
			if owed[sub] {
				sub.needsVerdict = true
				h.markDirtyLocked(g, sub.view, now, deliveryCauseSubscribe)
			}
		}
		misses := g.missesLocked(conn, epoch)
		if misses && sameUnseen {
			continue
		}
		g.sendFreshnessLocked(conn, misses)
	}
	return false
}

func (verdict deliveryFreshnessVerdict) equal(other deliveryFreshnessVerdict) bool {
	return verdict.unfetchable == other.unfetchable && slices.Equal(verdict.stale, other.stale) &&
		EqualStringPointers(verdict.lastError, other.lastError)
}

func (verdict deliveryFreshnessVerdict) asUnseen(unfetchable int) deliveryFreshnessVerdict {
	verdict.lastError, verdict.unfetchable = SeenDeliveryError(true, verdict.lastError), unfetchable
	return verdict
}

func (g *hubGeneration) countAnsweredLocked(sub *deliverySub) (changed bool) {
	before, count := g.seenUnfetchable[sub.conn], sub.view.unfetchable
	if sub.view.spec.reader == nil || count.read <= before.read {
		return false
	}
	g.seenUnfetchable[sub.conn] = count
	return before.read != 0 && count.seen != before.seen
}

func (g *hubGeneration) missesLocked(conn deliveryLiveConn, epoch <-chan struct{}) bool {
	for _, sub := range g.conns[conn] {
		if !sub.missesProject && (!sub.checksSight() || sub.epoch == epoch) {
			return false
		}
	}
	return true
}

func (g *hubGeneration) sendFreshnessLocked(conn deliveryLiveConn, missesProject bool) {
	verdict := g.sent
	if missesProject {
		unfetchable := g.seenUnfetchable[conn]
		if unfetchable.read == 0 {
			return
		}
		verdict = verdict.asUnseen(unfetchable.seen)
	}
	conn.Send(DeliveryLiveFreshness{
		Type: "freshness",
		Freshness: delivery.DeliveryFreshnessView{
			LastEventAt: SeenDeliveryEventAt(missesProject, g.fresh.lastEventAt), LastReconcileAt: g.fresh.lastReconcileAt,
			LastError: verdict.lastError, UnfetchableCount: verdict.unfetchable,
		},
		Stale: verdict.stale,
	})
}
