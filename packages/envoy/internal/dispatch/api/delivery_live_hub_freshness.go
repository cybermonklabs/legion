package api

import (
	"encoding/json"
	"log/slog"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// deliveryFreshnessRow is a deploy source's bookkeeping columns: as the trigger of
// project_deploy_sources writes them into a delivery_freshness notification (migration
// 20261123010254), and as the read after a LISTEN takes them (readFreshness).
type deliveryFreshnessRow struct {
	LastEventAt     *time.Time `json:"last_event_at"`
	LastReconcileAt *time.Time `json:"last_reconcile_at"`
	LastError       *string    `json:"last_error"`
}

// deliveryFreshnessErrorLength is how many characters of last_error a delivery_freshness
// notification carries: the trigger of project_deploy_sources sends left(new.last_error, 1000), as
// migration 0156's did for the settings row, while a stored error runs to delivery's
// maxLastErrorLength bytes and the note on its cut.
const deliveryFreshnessErrorLength = 1000

// freshnessError is lastError as a delivery_freshness notification carries it, and nil for nil:
// its first deliveryFreshnessErrorLength characters, the cut text.HeadRunes makes as Postgres's
// left does (goingItemText). The hub hears a source's error from those notifications and from its
// own reads of the sources (readFreshness, each recompute's rules through heardRules), and
// judgeLocked compares the text: a read that gave the hub the whole of a longer error would send
// every open page a frame, and the next notification would send the cut text back, while the
// error stood unchanged.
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

// applyFreshness applies one delivery_freshness payload to g, reading nothing: a deploy source's
// bookkeeping as the trigger of project_deploy_sources writes it (migration 20261123010254), its
// project, the repository it names (null for one reading the project's default repository) and
// its times and last error. It marks every evals view of the source's project that carries the
// project's deploy sources' freshness (markFreshnessViewsLocked). It moves the source repository
// it names, as the last read's rules find it (deliveryFreshnessHeard.rules), and the sources'
// freshness together, and counts the row (hearFreshnessLocked). A payload of no source the rules
// hold (an events source, a project with delivery off, the release before's singleton row) moves
// nothing of that: the next read takes the sources as they stand.
func (h *deliveryHub) applyFreshness(g *hubGeneration, payload string) {
	var row struct {
		Project string  `json:"project"`
		Repo    *string `json:"repo"`
		deliveryFreshnessRow
	}
	if err := json.Unmarshal([]byte(payload), &row); err != nil {
		slog.Warn("dispatch: delivery live hub could not read a freshness notification", "error", err)
		return
	}
	now := h.clock.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.markFreshnessViewsLocked(g, row.Project, now)
	repo := row.Repo
	if repo == nil {
		if defaulted, ok := g.fresh.rules.DefaultRepo(row.Project); ok {
			repo = defaulted
		}
	}
	if repo == nil {
		return
	}
	key := delivery.RuleKey(*repo)
	source, held := g.fresh.sources[key]
	if !held || source.Project != row.Project {
		return
	}
	h.hearFreshnessLocked(g, key, row.deliveryFreshnessRow, now)
}

// readFreshness reads the deploy sources' bookkeeping and applies it to g, after each LISTEN of g's
// listener, the first included (intake). A write of a source's bookkeeping alone (a reconcile pass,
// its error, a GitHub event) logs no delivery change and reaches the hub only as a
// delivery_freshness notification, which Postgres sends only to a connection that listens when
// the write commits. For one committed while the listener was down, or before its first LISTEN,
// which the generation's first recompute does not wait for, the hub would keep the older verdict,
// and the evals views that carry the freshness their older body, until that source's next such
// write: a recompute's rules keep what the hub heard of a source (heardRules). The read follows
// the LISTEN, so it holds every row committed before it. It applies its rows only when g has heard
// none since it began (heard): every commit after the LISTEN is notified, in commit order, so once
// a row has been heard the notifications alone reach the newest, and the read's rows, which may be
// older, would replace them. Each held source whose bookkeeping it moves marks the freshness views
// of its project, as a notification does. Before any read has given g its sources, it holds the
// read's, so a notification after this LISTEN has a source to move and the first recompute keeps
// what was heard (recompute). A read that fails is tried again a second later.
func (h *deliveryHub) readFreshness(g *hubGeneration) {
	h.mu.Lock()
	heard := g.heard
	h.mu.Unlock()
	rules, err := delivery.ReadSourceRules(g.readContext(), h.server.deps.Store.Pool)
	if err != nil {
		if g.ctx.Err() == nil {
			slog.Warn("dispatch: delivery live hub could not read the deploy sources' freshness; retrying", "error", err)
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
	if g.fresh.rules == nil {
		g.fresh.heardRules(rules)
		g.heard++
		return
	}
	for _, rule := range rules.All() {
		key := delivery.RuleKey(rule.DeployRepo)
		source, held := g.fresh.sources[key]
		if !held || source.Project != rule.Project {
			continue
		}
		row := deliveryFreshnessRow{
			LastEventAt: rule.LastEventAt, LastReconcileAt: rule.LastReconcileAt, LastError: freshnessError(rule.LastError),
		}
		if sameTime(source.LastEventAt, row.LastEventAt) && sameTime(source.LastReconcileAt, row.LastReconcileAt) &&
			equalPointers(source.LastError, row.LastError) {
			continue
		}
		h.markFreshnessViewsLocked(g, rule.Project, now)
		h.hearFreshnessLocked(g, key, row, now)
	}
}

// sameTime reports whether a and b are both nil, or the same instant.
func sameTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

// markFreshnessViewsLocked marks every evals view of project that carries its deploy sources'
// freshness (deliveryLiveSpec.freshness), whose next read answers it: a source's bookkeeping logs
// no change, so nothing else marks them.
func (h *deliveryHub) markFreshnessViewsLocked(g *hubGeneration, project string, now time.Time) {
	for _, view := range g.views {
		if view.spec.freshness && view.spec.project == project {
			h.markDirtyLocked(g, view, now, deliveryCauseChange)
		}
	}
}

// hearFreshnessLocked applies row to the held source at key and the sources' freshness together,
// counts it (heard), and sends every open page the verdict when it changed.
func (h *deliveryHub) hearFreshnessLocked(g *hubGeneration, key string, row deliveryFreshnessRow, now time.Time) {
	source := g.fresh.sources[key]
	source.LastEventAt, source.LastReconcileAt, source.LastError = row.LastEventAt, row.LastReconcileAt, row.LastError
	g.fresh.sources[key] = source
	g.fresh.combine()
	g.heard++
	h.judgeLocked(g, now)
	// The threshold moved with the reconcile time: the worker re-arms its timer.
	signal(g.wakeWork)
}

// verdictLocked is g's freshness verdict as of now.
func (g *hubGeneration) verdictLocked(now time.Time) deliveryFreshnessVerdict {
	stale := []string{}
	if last := g.fresh.lastReconcileAt; last != nil && now.Sub(*last) > deliveryStaleAfter {
		stale = append(stale, deliveryReconciledSources...)
	}
	return deliveryFreshnessVerdict{lastError: g.fresh.lastError, stale: stale, unfetchable: g.fresh.unfetchable}
}

// judgeLocked sends every open page a freshness frame when g's verdict changed since the last one,
// and nothing otherwise; nothing at all before the first recompute set it. A subscription is sent
// the last one after its first answer (answerLocked).
func (h *deliveryHub) judgeLocked(g *hubGeneration, now time.Time) {
	if !g.known {
		return
	}
	verdict := g.verdictLocked(now)
	if verdict.unfetchable == g.sent.unfetchable && slices.Equal(verdict.stale, g.sent.stale) &&
		equalPointers(verdict.lastError, g.sent.lastError) {
		return
	}
	g.sent = verdict
	frame := g.freshnessFrameLocked(verdict)
	for conn := range g.conns {
		conn.Send(frame)
	}
}

// freshnessFrameLocked is the freshness frame naming verdict, with the times as last heard.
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
