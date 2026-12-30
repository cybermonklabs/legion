package core

import (
	"context"
	"log"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (h *DeliveryHub) work(g *hubGeneration) {
	select {
	case <-g.ctx.Done():
		return
	case <-g.ready:
	}
	var timer HubTimer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for {
		accessEpoch := h.Server.SocketAccess.Epoch()
		h.refreshSocketReaders(g)
		h.proveBodies(g)
		for h.runDue(g) {
		}
		now := h.Clock.Now()
		h.mu.Lock()
		h.judgeLocked(g, now)
		next, ok := h.nextWakeLocked(g, now)
		h.mu.Unlock()
		if timer != nil {
			timer.Stop()
			timer = nil
		}
		if ok {
			timer = h.Clock.At(next, func() { Signal(g.wakeWork) })
		}
		select {
		case <-g.ctx.Done():
			return
		case <-accessEpoch:
		case <-g.wakeWork:
		}
	}
}

func (h *DeliveryHub) runDue(g *hubGeneration) bool {
	now := h.Clock.Now()
	h.mu.Lock()
	var due *deliveryView
	var dueAt time.Time
	var cause string
	var reader *deliverySub
	for _, view := range g.views {
		at, why, ok := view.dueAt()
		if !ok || at.After(now) || due != nil && !at.Before(dueAt) {
			continue
		}
		if present := view.presentReader(); present != nil {
			due, dueAt, cause, reader = view, at, why, present
		}
	}
	if due != nil && due.spec.reader != nil {
		due.spec.readerEpoch = reader.readerEpoch
	}
	h.mu.Unlock()
	switch {
	case due == nil:
		return false
	case cause == deliveryCauseExpiry:
		h.expire(g, due)
	default:
		h.recompute(g, due, cause)
	}
	return true
}

func (view *deliveryView) dueAt() (time.Time, string, bool) {
	if view.computing {
		return time.Time{}, "", false
	}
	if view.dirty {
		at := view.lastDirty.Add(viewQuiet)
		if latest := view.firstDirty.Add(viewMaxWait); latest.Before(at) {
			at = latest
		}
		if view.immediate {
			at = view.firstDirty
		}
		if at.Before(view.notBefore) {
			at = view.notBefore
		}
		return at, view.cause, true
	}
	if view.body != nil && !view.expiry.IsZero() {
		return view.expiry, deliveryCauseExpiry, true
	}
	return time.Time{}, "", false
}

func (h *DeliveryHub) nextWakeLocked(g *hubGeneration, now time.Time) (time.Time, bool) {
	var next time.Time
	consider := func(at time.Time) {
		if next.IsZero() || at.Before(next) {
			next = at
		}
	}
	for _, view := range g.views {
		if at, _, ok := view.dueAt(); ok && view.presentReader() != nil {
			consider(at)
		}
		for sub := range view.subs {
			if !sub.rereadAt.IsZero() {
				consider(sub.rereadAt)
			}
		}
	}
	if !g.proveAt.IsZero() {
		consider(g.proveAt)
	}
	if g.known && g.fresh.lastReconcileAt != nil {
		if crossing := g.fresh.lastReconcileAt.Add(deliveryStaleAfter).Add(time.Nanosecond); crossing.After(now) {
			consider(crossing)
		}
	}
	return next, !next.IsZero()
}

type deliveryViewRead struct {
	viewer            *model.Viewer
	seq, wireSeq      int64
	changedAt         *time.Time
	settings          delivery.DeliverySettings
	pop               deliveryPopulation
	pipe              pipelinePopulation
	from, at          time.Time
	body              deliveryLiveEncoded
	expiry            time.Time
	issues, ancestors map[string]struct{}
	sessions          map[string]string
	p0                map[string]struct{}
	prs, runs         int
	unfetchable       int
	times             deliveryRecomputeTimes
	marks             map[string]int
}

func (h *DeliveryHub) recompute(g *hubGeneration, view *deliveryView, cause string) {
	started := time.Now()
	h.mu.Lock()
	view.computing = true
	spec, epoch, heard := view.spec, g.epoch, g.heard
	checks := view.legionSubsLocked()
	h.mu.Unlock()
	h.note(deliveryHubNote{what: "recompute begin", view: spec.key, cause: cause})

	read, err := h.read(g, view, spec, epoch)
	classes := spec.classes()
	code, message, refused := classes.Reads.refusal(err)
	if err == nil || refused {
		if checkErr := h.recheckLegionSubs(g.readContext(), checks); checkErr != nil {
			err, refused = checkErr, false
		}
	}
	missed := false
	if err == nil && classes.Reads == viewReadsDelivery && spec.reader == nil {
		missed, err = h.missedAccessChange(g.readContext(), view, spec)
	}
	h.note(deliveryHubNote{what: "recompute read", view: spec.key, cause: cause, through: read.seq})

	now := h.Clock.Now()
	h.mu.Lock()
	view.computing, view.readingSeq = false, 0
	noProject := refused && spec.reader == nil && code == apicode.ProjectNotFound
	if err == nil || refused && !noProject {
		h.holdLegionSubsLocked(g, view, checks, now)
	}
	if read.p0 != nil {
		g.installP0Locked(read.p0)
	}
	g.p0Heard = nil
	sent := 0
	switch {
	case g.views[spec.key] != view:
	case missed:
		h.markDirtyLocked(g, view, now, deliveryCauseSubscribe)
	case (err == nil || refused) && read.viewer != nil && !spec.answers(*spec.reader, *read.viewer):
		if spec.isScopedDelivery() && !epochEnded(spec.readerEpoch) {
			h.Server.SocketAccess.Invalidate()
		}
		h.markDirtyLocked(g, view, now, deliveryMarkRetry)
	case refused:
		view.body, view.expiry, view.seq = nil, time.Time{}, read.seq
		checked := checkedSubs(checks)
		for sub := range view.subs {
			if h.joinedUncheckedLocked(g, sub, checked, now) || sub.told {
				continue
			}
			sub.conn.Send(LiveRefusal(sub.id, code, message))
			sub.told, sub.toldUnread, sub.needsSnapshot = true, false, true
			sent++
		}
	case err != nil:
		if g.ctx.Err() == nil {
			slog.Warn("dispatch: delivery live recompute failed; retrying", "view", spec.kind, "error", err)
			sent = view.tellUnreadLocked()
		}
		if !view.dirty {
			view.dirty, view.firstDirty, view.cause = true, now, cause
		}
		view.lastDirty, view.notBefore = now, now.Add(deliveryLiveRetry)
		view.countMark(deliveryMarkRetry)
	default:
		if g.epoch != epoch {
			read.seq, read.wireSeq, read.changedAt = 0, 0, nil
		}
		body := &read.body
		if spec.isScopedDelivery() && view.body != nil && read.unfetchable == view.population().unfetchable &&
			EqualStringPointers(read.settings.LastError, view.settings.LastError) {
			if _, changed := diffDeliveryBody(read.body, view.body.revs); !changed {
				body = view.body
			}
		}
		g.reads++
		view.settings, view.pop, view.pipe, view.readFrom = read.settings, read.pop, read.pipe, read.from
		view.body, view.bodyEpoch, view.readOrder = body, spec.readerEpoch, g.reads
		view.seq, view.wireSeq, view.changedAt = read.seq, read.wireSeq, read.changedAt
		view.from, view.at, view.expiry = read.from, read.at, read.expiry
		view.issues, view.ancestors, view.sessions = read.issues, read.ancestors, read.sessions
		sending := time.Now()
		if classes.Reads == ViewReadsLegion {
			sent = h.sendCheckedLocked(g, view, checks, now)
		} else {
			sent = h.sendLocked(g, view)
		}
		read.times.diff = time.Since(sending)
		if classes.Reads != viewReadsDelivery {
			break
		}
		unfetchable := read.unfetchable
		if spec.reader != nil {
			unfetchable = g.fresh.unfetchable
		}
		if !g.known {
			kept := g.fresh
			g.fresh = deliveryFreshnessHeard{
				lastEventAt: read.settings.LastEventAt, lastReconcileAt: read.settings.LastReconcileAt,
				lastError: freshnessError(read.settings.LastError), unfetchable: unfetchable,
			}
			g.sent, g.known = g.verdictLocked(now), true
			if g.heard != heard {
				g.fresh.lastEventAt, g.fresh.lastReconcileAt, g.fresh.lastError = kept.lastEventAt, kept.lastReconcileAt, kept.lastError
				h.judgeLocked(g, now)
			}
		} else {
			g.fresh.unfetchable = unfetchable
			h.judgeLocked(g, now)
		}
	}
	h.recheckHeardLocked(g, view, now)
	subscribers := len(view.subs)
	h.mu.Unlock()
	h.finishRecompute(spec, cause, started, read.prs, read.runs, subscribers, sent, read.times, read.marks)
}

func (h *DeliveryHub) read(g *hubGeneration, view *deliveryView, spec deliveryLiveSpec, epoch int64) (deliveryViewRead, error) {
	ctx, pool := g.readContext(), h.Server.Deps.Store.Pool
	classes := spec.classes()
	var read deliveryViewRead
	started := time.Now()
	head, err := delivery.ChangesHead(ctx, pool)
	read.times.read = time.Since(started)
	if err != nil {
		return read, err
	}
	read.seq, read.wireSeq, read.changedAt = head.Seq, head.Seq, head.At
	h.note(deliveryHubNote{what: "recompute position", view: spec.key, through: read.seq})
	h.mu.Lock()
	view.readingSeq, view.reading = read.seq, true
	if g.epoch == epoch {
		view.dirty, view.immediate = false, false
		read.marks, view.marks = view.marks, nil
	}
	if classes.unownedP0 {
		g.p0Heard = map[string]bool{}
	}
	h.mu.Unlock()
	if classes.unownedP0 {
		started = time.Now()
		read.p0, err = delivery.OpenP0Keys(ctx, pool)
		read.times.read += time.Since(started)
		if err != nil {
			return read, err
		}
	}
	ctx = h.viewContext(ctx, spec)
	started = time.Now()
	if spec.isScopedDelivery() {
		shown, err := delivery.ChangesHead(ctx, pool)
		if err != nil {
			return read, err
		}
		read.wireSeq, read.changedAt = shown.Seq, shown.At
	}
	now := h.Clock.Now()
	body, err := classes.read(h, ctx, spec, now, &read)
	if err == nil {
		body, err = h.Server.projectLiveAnswer(ctx, body)
	}
	read.times.read += time.Since(started) - read.times.compute
	if err != nil {
		return read, err
	}
	started = time.Now()
	read.body, read.times.revision, err = encodeDeliveryBody(spec.kind, body)
	read.times.encode = time.Since(started) - read.times.revision
	return read, err
}

func (h *DeliveryHub) readLegionBoardView(ctx context.Context, spec deliveryLiveSpec, now time.Time, read *deliveryViewRead) (any, error) {
	if _, err := h.Server.LoadProject(ctx, h.Server.Deps.Store.Pool, spec.project); err != nil {
		return nil, err
	}
	board, err := h.Server.ReadLegionBoard(ctx, spec.project, spec.visible, now)
	if err != nil {
		return nil, err
	}
	if spec.reader != nil {
		read.viewer = &board.Reader
	}
	computing := time.Now()
	read.issues = board.issueKeys()
	body := LegionBoardCompute(board, now)
	read.times.compute = time.Since(computing)
	read.times.board = board.times
	return body, nil
}

func (h *DeliveryHub) readLegionIssueView(ctx context.Context, spec deliveryLiveSpec, now time.Time, read *deliveryViewRead) (any, error) {
	answer, err := h.Server.ReadLegionIssue(ctx, spec.issue, nil)
	if spec.reader != nil {
		read.viewer = &answer.readFor
	}
	if err != nil {
		return nil, err
	}
	return answer, nil
}

func (h *DeliveryHub) readPipelineView(ctx context.Context, spec deliveryLiveSpec, now time.Time, read *deliveryViewRead) (any, error) {
	pool := h.Server.Deps.Store.Pool
	var err error
	if read.settings, err = delivery.GetSettings(ctx, pool); err != nil {
		return nil, err
	}
	read.at = now
	if spec.at != nil {
		read.at = *spec.at
	}
	if read.pipe, err = h.Server.ReadPipelinePopulation(ctx, read.settings, read.at); err != nil {
		return nil, err
	}
	if spec.reader != nil {
		read.viewer = &read.pipe.leadTimes.readFor
	}
	computing := time.Now()
	body := deliveryPipelineCompute(read.settings, read.pipe, read.at, now)
	if spec.at == nil {
		read.expiry = pipelineNextExpiry(read.pipe, now)
	}
	read.from = measures.WindowStart(read.at)
	read.prs, read.runs = len(read.pipe.leadTimes.prs), len(read.pipe.checks.Runs)+len(read.pipe.deploys.Runs)
	read.unfetchable = read.pipe.leadTimes.unfetchable
	read.times.compute = time.Since(computing)
	return body, nil
}

func (h *DeliveryHub) readDeliveryView(ctx context.Context, spec deliveryLiveSpec, now time.Time, read *deliveryViewRead) (any, error) {
	pool := h.Server.Deps.Store.Pool
	var err error
	if read.settings, err = delivery.GetSettings(ctx, pool); err != nil {
		return nil, err
	}
	from, to := spec.from, spec.to
	if spec.preset > 0 {
		from, to = now.Add(-spec.days()), now
	}
	if read.pop, err = h.Server.ReadDeliveryPopulation(ctx, read.settings, from, to, spec.query, spec.kind == deliveryLiveTimeline); err != nil {
		return nil, err
	}
	if spec.reader != nil {
		read.viewer = &read.pop.readFor
	}
	read.issues = map[string]struct{}{}
	read.sessions = map[string]string{}
	labeled := read.pop.labeled()
	name := func(issue *string, sessions []string) {
		if !labeled {
			return
		}
		if issue != nil {
			read.issues[*issue] = struct{}{}
		}
		for _, session := range sessions {
			read.sessions[session] = delivery.SessionTitle(read.pop.titles, session)
		}
	}
	for _, pr := range read.pop.prs {
		name(pr.IssueKey, pr.Sessions)
	}
	for _, pr := range read.pop.waiting {
		name(pr.IssueKey, pr.Sessions)
	}
	if read.ancestors, err = delivery.IssueAncestors(ctx, pool, slices.Sorted(maps.Keys(read.issues)), ParentDepthCap); err != nil {
		return nil, err
	}
	selected, err := h.Server.ProjectDeliverySelection(ctx, read.pop)
	if err != nil {
		return nil, err
	}
	computing := time.Now()
	body := deliveryLiveCompute(spec.kind, read.settings, selected, from, to, now)
	if spec.preset > 0 {
		read.expiry = nextExpiry(read.pop, spec.days(), now)
	}
	read.from = from
	read.prs, read.runs = len(read.pop.prs), len(read.pop.applyRuns)+len(read.pop.windowRuns)
	read.unfetchable = read.pop.unfetchable
	read.times.compute = time.Since(computing)
	return body, nil
}

func (h *DeliveryHub) expire(g *hubGeneration, view *deliveryView) {
	started := time.Now()
	h.mu.Lock()
	view.computing = true
	spec, settings, pop, pipe := view.spec, view.settings, view.pop, view.pipe
	h.mu.Unlock()
	h.note(deliveryHubNote{what: "recompute begin", view: spec.key, cause: deliveryCauseExpiry})

	now, ctx := h.Clock.Now(), h.viewContext(g.readContext(), spec)
	var times deliveryRecomputeTimes
	computing := time.Now()
	var body any
	var err error
	var from, at, expiry time.Time
	var prs, runs int
	if spec.kind == deliveryLivePipeline {
		at = now
		narrowed := pipe.narrowedTo(settings, at)
		body = deliveryPipelineCompute(settings, narrowed, at, now)
		expiry = pipelineNextExpiry(narrowed, now)
		from = measures.WindowStart(at)
		prs, runs = len(narrowed.leadTimes.prs), len(narrowed.checks.Runs)+len(narrowed.deploys.Runs)
	} else {
		from = now.Add(-spec.days())
		narrowed := pop.narrowedTo(settings, from)
		var selected deliveryPopulation
		if selected, err = h.Server.ProjectDeliverySelection(ctx, narrowed); err == nil {
			body = deliveryLiveCompute(spec.kind, settings, selected, from, now, now)
		}
		expiry = nextExpiry(narrowed, spec.days(), now)
		prs, runs = len(narrowed.prs), len(narrowed.applyRuns)+len(narrowed.windowRuns)
	}
	if err == nil {
		body, err = h.Server.projectLiveAnswer(ctx, body)
	}
	times.compute = time.Since(computing)
	encoding := time.Now()
	var encoded deliveryLiveEncoded
	if err == nil {
		encoded, times.revision, err = encodeDeliveryBody(spec.kind, body)
	}
	times.encode = time.Since(encoding) - times.revision

	h.mu.Lock()
	view.computing = false
	sent := 0
	switch {
	case g.views[spec.key] != view:
	case err != nil:
		if g.ctx.Err() == nil {
			slog.Warn("dispatch: delivery live expiry failed; reading the view again", "view", spec.kind, "error", err)
		}
		h.markDirtyLocked(g, view, now, deliveryMarkRetry)
		view.notBefore = now.Add(deliveryLiveRetry)
	case view.staleEpoch():
		h.markDirtyLocked(g, view, now, deliveryMarkRetry)
	default:
		view.body, view.from, view.at, view.expiry = &encoded, from, at, expiry
		sending := time.Now()
		sent = h.sendLocked(g, view)
		times.diff = time.Since(sending)
	}
	subscribers := len(view.subs)
	h.mu.Unlock()
	h.finishRecompute(spec, deliveryCauseExpiry, started, prs, runs, subscribers, sent, times, map[string]int{deliveryCauseExpiry: 1})
}

type deliveryRecomputeTimes struct {
	read, compute, encode, revision, diff time.Duration
	board                                 legionBoardReadTimes
}

func (h *DeliveryHub) finishRecompute(spec deliveryLiveSpec, cause string, started time.Time, prs, runs, subscribers, sent int, times deliveryRecomputeTimes, marks map[string]int) {
	ms := func(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }
	board := times.board
	other := times.read - board.cards - board.priority - board.telemetry
	log.Printf("dispatch: delivery live recompute view=%s cause=%s elapsed_ms=%d prs=%d runs=%d subscribers=%d sent=%d read_ms=%.1f compute_ms=%.1f encode_ms=%.1f revision_ms=%.1f diff_ms=%.1f read_cards_ms=%.1f read_priority_ms=%.1f read_telemetry_ms=%.1f read_wait_ms=%.1f read_other_ms=%.1f marks=%s",
		spec.kind, cause, time.Since(started).Milliseconds(), prs, runs, subscribers, sent,
		ms(times.read), ms(times.compute), ms(times.encode), ms(times.revision), ms(times.diff),
		ms(board.cards), ms(board.priority), ms(board.telemetry), ms(board.wait), ms(other),
		recomputeMarks(marks))
	h.note(deliveryHubNote{what: "recompute end", view: spec.key, cause: cause, sent: sent})
}

func recomputeMarks(marks map[string]int) string {
	if len(marks) == 0 {
		return "none"
	}
	var field []byte
	for _, kind := range slices.Sorted(maps.Keys(marks)) {
		if len(field) > 0 {
			field = append(field, ',')
		}
		field = append(append(field, kind...), ':')
		field = strconv.AppendInt(field, int64(marks[kind]), 10)
	}
	return string(field)
}

func deliveryLiveCompute(kind string, settings delivery.DeliverySettings, pop deliveryPopulation, from, to, now time.Time) any {
	if kind == deliveryLiveTimeline {
		return deliveryTimelineCompute(settings, pop, from, to, now)
	}
	return deliveryMeasuresCompute(settings, pop, from, to, now)
}

func (h *DeliveryHub) sendLocked(g *hubGeneration, view *deliveryView) int {
	sent := 0
	for sub := range view.subs {
		if h.answerLocked(g, sub) {
			sent++
		}
	}
	return sent
}

func (h *DeliveryHub) sendCheckedLocked(g *hubGeneration, view *deliveryView, checks []legionSubCheck, now time.Time) int {
	checked := checkedSubs(checks)
	sent := 0
	for sub := range view.subs {
		if !h.joinedUncheckedLocked(g, sub, checked, now) && h.answerLocked(g, sub) {
			sent++
		}
	}
	return sent
}

func checkedSubs(checks []legionSubCheck) map[*deliverySub]bool {
	checked := make(map[*deliverySub]bool, len(checks))
	for _, check := range checks {
		checked[check.sub] = true
	}
	return checked
}

func (h *DeliveryHub) joinedUncheckedLocked(g *hubGeneration, sub *deliverySub, checked map[*deliverySub]bool, now time.Time) bool {
	if sub.view.spec.classes().Reads != ViewReadsLegion || checked[sub] {
		return false
	}
	h.markDirtyLocked(g, sub.view, now, deliveryCauseSubscribe)
	return true
}

func (h *DeliveryHub) answerLocked(g *hubGeneration, sub *deliverySub) bool {
	sent := h.answerBodyLocked(sub)
	if sub.needsVerdict {
		sub.needsVerdict = false
		if g.known {
			g.told[sub.conn] = nil
			h.tellVerdictLocked(g, sub.conn, nil)
		}
	}
	return sent
}

func (h *DeliveryHub) answerBodyLocked(sub *deliverySub) bool {
	view := sub.view
	sub.told, sub.toldUnread = false, false
	if sub.needsSnapshot {
		h.sendBodyLocked(sub, view.body.snapshot(sub.id, view.wireSeq, view.changedAt))
		sub.revs, sub.needsSnapshot = view.body.revs, false
		return true
	}
	delta, changed := diffDeliveryBody(*view.body, sub.revs)
	if !changed {
		return false
	}
	delta.Sub, delta.Seq, delta.ChangedAt = sub.id, strconv.FormatInt(view.wireSeq, 10), view.changedAt
	h.sendBodyLocked(sub, delta)
	sub.revs = view.body.revs
	return true
}
