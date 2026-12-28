package api

import (
	"context"
	"log"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (h *deliveryHub) work(g *hubGeneration) {
	select {
	case <-g.ctx.Done():
		return
	case <-g.ready:
	}
	var timer hubTimer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	kept := map[*deliverySub]struct{}{}
	for {
		accessEpoch := h.server.socketAccess.Epoch()
		h.refreshSocketReaders(g, kept)
		h.proveBodies(g)
		for h.runDue(g) {
		}
		now := h.clock.Now()
		h.mu.Lock()
		h.judgeLocked(g, now)
		next, ok := h.nextWakeLocked(g, now)
		h.mu.Unlock()
		if retry := now.Add(deliveryLiveRetry); len(kept) > 0 && (!ok || retry.Before(next)) {
			next, ok = retry, true
		}
		if timer != nil {
			timer.Stop()
			timer = nil
		}
		if ok {
			timer = h.clock.At(next, func() { signal(g.wakeWork) })
		}
		select {
		case <-g.ctx.Done():
			return
		case <-accessEpoch:
		case <-g.wakeWork:
		}
	}
}

func (h *deliveryHub) runDue(g *hubGeneration) bool {
	now := h.clock.Now()
	h.mu.Lock()
	var due *deliveryView
	var dueAt time.Time
	var cause string
	for _, view := range g.views {
		at, why, ok := view.dueAt()
		if ok && !at.After(now) && (due == nil || at.Before(dueAt)) {
			due, dueAt, cause = view, at, why
		}
	}
	var reader *deliverySub
	if due != nil {
		reader = due.presentReader()
	}
	if reader != nil {
		caller := reader.caller
		due.spec.reader, due.spec.readerEpoch = &caller, reader.readerEpoch
	}
	h.mu.Unlock()
	switch {
	case reader == nil:
		return false
	case cause == deliveryCauseExpiry:
		h.expire(g, due)
	default:
		h.recompute(g, due, cause)
	}
	return true
}

func (view *deliveryView) dueAt() (time.Time, string, bool) {
	if view.computing || view.presentReader() == nil {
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

func (h *deliveryHub) nextWakeLocked(g *hubGeneration, now time.Time) (time.Time, bool) {
	var next time.Time
	consider := func(at time.Time) {
		if next.IsZero() || at.Before(next) {
			next = at
		}
	}
	for _, view := range g.views {
		if at, _, ok := view.dueAt(); ok {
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
	seq               int64
	wireSeq           int64
	changedAt         *time.Time
	settings          delivery.DeliverySettings
	pop               deliveryPopulation
	pipe              pipelinePopulation
	from, at          time.Time
	body              deliveryLiveEncoded
	inputs            deliveryInputs
	expiry            time.Time
	issues, ancestors map[string]struct{}
	sessions          map[string]string
	p0                map[string]struct{}
	prs, runs         int
	unfetchable       int
	times             deliveryRecomputeTimes
	marks             map[string]int
}

func (h *deliveryHub) recompute(g *hubGeneration, view *deliveryView, cause string) {
	started := time.Now()
	h.mu.Lock()
	view.computing = true
	spec, epoch, heard := view.spec, g.epoch, g.heard
	checks := view.legionSubsLocked()
	h.mu.Unlock()
	h.note(deliveryHubNote{what: "recompute begin", view: spec.key, cause: cause})

	read, err := h.read(g, view, spec, epoch)
	classes := spec.classes()
	code, message, refused := classes.reads.refusal(err)
	if err == nil || refused {
		if checkErr := h.recheckLegionSubs(g.readContext(), checks); checkErr != nil {
			err, refused = checkErr, false
		}
	}
	missed := false
	if err == nil && classes.reads == viewReadsDelivery && spec.shared() {
		missed, err = h.missedAccessChange(g.readContext(), view, spec)
	}
	h.note(deliveryHubNote{what: "recompute read", view: spec.key, cause: cause, through: read.seq})

	now := h.clock.Now()
	h.mu.Lock()
	view.computing, view.readingSeq = false, 0
	noProject := refused && code == apicode.ProjectNotFound.V1Name() && read.viewer != nil && access.SeesEveryRow(*read.viewer)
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
	case err == nil && spec.isScopedDelivery() && read.viewer != nil && !spec.answers(*spec.reader, *read.viewer):
		// The next refresh of the reader moves it to another view, or finds no body here and asks for one.
		view.body, view.bodyEpoch, view.expiry = nil, nil, time.Time{}
	case (err == nil || refused) && read.viewer != nil && !spec.answers(*spec.reader, *read.viewer):
		// The reader of this read may not stay on the view. The next one is made for a reader who does (runDue).
		h.markDirtyLocked(g, view, now, deliveryMarkRetry)
	case refused:
		view.body, view.expiry, view.seq = nil, time.Time{}, read.seq
		checked := checkedSubs(checks)
		for sub := range view.subs {
			if h.joinedUncheckedLocked(g, sub, checked, now) || sub.told {
				continue
			}
			sub.conn.Send(liveRefusal(sub.id, code, message))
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
		prevUnfetchable, prevHasUnfetchable := view.unfetchable, view.hasUnfetchable
		body := &read.body
		if spec.isScopedDelivery() && view.body != nil &&
			read.unfetchable == view.unfetchable && equalStringPointers(read.settings.LastError, view.settings.LastError) {
			// The time in a body that says the same would tell its reader, on a new page, of a change hidden from them.
			if _, changed := diffDeliveryBody(read.body, view.body.revs); !changed {
				body = view.body
			}
		}
		view.settings, view.pop, view.pipe, view.readFrom = read.settings, read.pop, read.pipe, read.from
		view.body, view.bodyEpoch, view.seq, view.wireSeq, view.changedAt = body, spec.readerEpoch, read.seq, read.wireSeq, read.changedAt
		view.inputs = read.inputs
		view.from, view.at, view.expiry = read.from, read.at, read.expiry
		view.issues, view.ancestors, view.sessions = read.issues, read.ancestors, read.sessions
		view.unfetchable, view.hasUnfetchable = read.unfetchable, classes.reads == viewReadsDelivery
		sending := time.Now()
		if classes.reads == viewReadsLegion {
			sent = h.sendCheckedLocked(g, view, checks, now)
		} else {
			sent = h.sendLocked(g, view)
		}
		read.times.diff = time.Since(sending)
		if classes.reads != viewReadsDelivery {
			break
		}
		scoped := spec.isScoped()
		if !g.known {
			if read.settings.LastError != nil {
				slog.Warn("dispatch: delivery reconcile error", "error", *read.settings.LastError)
			}
			kept := g.fresh
			sharedUnfetchable := read.unfetchable
			if scoped {
				sharedUnfetchable = 0
			}
			g.fresh = deliveryFreshnessHeard{
				lastEventAt: read.settings.LastEventAt, lastReconcileAt: read.settings.LastReconcileAt,
				lastError: freshnessError(read.settings.LastError), unfetchable: sharedUnfetchable,
			}
			g.sent, g.known = g.verdictLocked(now), true
			if g.heard != heard {
				g.fresh.lastEventAt, g.fresh.lastReconcileAt, g.fresh.lastError = kept.lastEventAt, kept.lastReconcileAt, kept.lastError
				h.judgeLocked(g, now)
			}
		} else if scoped {
			if prevHasUnfetchable && prevUnfetchable != read.unfetchable {
				h.sendScopedFreshnessLocked(g, view, now)
			}
		} else {
			g.fresh.unfetchable = read.unfetchable
			h.judgeLocked(g, now)
		}
	}
	h.recheckHeardLocked(g, view, now)
	subscribers := len(view.subs)
	h.mu.Unlock()
	h.finishRecompute(spec, cause, started, read.prs, read.runs, subscribers, sent, read.times, read.marks)
}

func (h *deliveryHub) read(g *hubGeneration, view *deliveryView, spec deliveryLiveSpec, epoch int64) (deliveryViewRead, error) {
	ctx, pool := g.readContext(), h.server.deps.Store.Pool
	classes := spec.classes()
	var read deliveryViewRead
	started := time.Now()
	var head, visibleHead delivery.ChangeCursor
	var err error
	if spec.isScoped() {
		head, visibleHead, err = delivery.ChangesHeadForViewer(ctx, pool, *spec.reader.Viewer)
	} else {
		head, err = delivery.ChangesHead(ctx, pool)
		visibleHead = head
	}
	read.times.read = time.Since(started)
	if err != nil {
		return read, err
	}
	read.seq, read.wireSeq, read.changedAt = head.Seq, visibleHead.Seq, visibleHead.At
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
	for {
		readCtx, kept := h.asReaderOf(ctx, spec)
		now := h.clock.Now()
		started = time.Now()
		body, err := classes.read(h, readCtx, spec, now, &read)
		read.times.read += time.Since(started) - read.times.compute
		if err == nil {
			body, err = h.server.projectLiveDeliveryAnswer(readCtx, body)
		}
		if kept && !h.server.nothingRestricted() {
			continue
		}
		if err != nil {
			return read, err
		}
		started = time.Now()
		read.body, read.times.revision, err = encodeDeliveryBody(spec.kind, body)
		read.times.encode = time.Since(started) - read.times.revision
		return read, err
	}
}

func (h *deliveryHub) readLegionBoardView(ctx context.Context, spec deliveryLiveSpec, now time.Time, read *deliveryViewRead) (any, error) {
	viewer := viewerFrom(ctx)
	read.viewer = &viewer
	if _, err := h.server.loadProject(ctx, h.server.deps.Store.Pool, spec.project); err != nil {
		return nil, err
	}
	board, err := h.server.readLegionBoard(ctx, spec.project, spec.visible, now)
	if err != nil {
		return nil, err
	}
	read.viewer = &board.readFor
	computing := time.Now()
	read.issues = board.issueKeys()
	body := legionBoardCompute(board, now)
	read.times.compute = time.Since(computing)
	read.times.board = board.times
	return body, nil
}

func (h *deliveryHub) readLegionIssueView(ctx context.Context, spec deliveryLiveSpec, now time.Time, read *deliveryViewRead) (any, error) {
	answer, err := h.server.readLegionIssue(ctx, spec.issue, nil)
	read.viewer = &answer.readFor
	if err != nil {
		return nil, err
	}
	return answer, nil
}

func deliveryViewContext(ctx context.Context) context.Context {
	return store.WithOwnerRules(ctx, liveSocketRoute, []store.OwnerRule{
		store.OwnerReadsAccess, store.OwnerFiltersIssueKeys, store.OwnerReadsRepositoryReferences,
		store.OwnerReadsIssueInheritance, store.OwnerWalksIssueTree,
		delivery.OwnerReadsDeliverySettings, delivery.OwnerManagesSessionGroups, ownerComparesDeliveryInputs,
	})
}

func (h *deliveryHub) readPipelineView(ctx context.Context, spec deliveryLiveSpec, now time.Time, read *deliveryViewRead) (any, error) {
	ctx = deliveryViewContext(ctx)
	pool := h.server.deps.Store.Pool
	var err error
	if read.settings, err = delivery.GetSettings(ctx, pool); err != nil {
		return nil, err
	}
	read.at = now
	if spec.at != nil {
		read.at = *spec.at
	}
	if read.pipe, err = h.server.readPipelinePopulation(ctx, read.settings, read.at); err != nil {
		return nil, err
	}
	read.inputs, read.viewer = read.pipe.leadTimes.inputs, read.pipe.leadTimes.readFor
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

func (h *deliveryHub) readDeliveryView(ctx context.Context, spec deliveryLiveSpec, now time.Time, read *deliveryViewRead) (any, error) {
	ctx = deliveryViewContext(ctx)
	pool := h.server.deps.Store.Pool
	var err error
	if read.settings, err = delivery.GetSettings(ctx, pool); err != nil {
		return nil, err
	}
	from, to := spec.from, spec.to
	if spec.preset > 0 {
		from, to = now.Add(-spec.days()), now
	}
	if read.pop, err = h.server.readDeliveryPopulation(ctx, read.settings, from, to, spec.query, spec.kind == deliveryLiveTimeline); err != nil {
		return nil, err
	}
	read.inputs, read.viewer = read.pop.inputs, read.pop.readFor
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
	if read.ancestors, err = delivery.IssueAncestors(ctx, pool, slices.Sorted(maps.Keys(read.issues)), parentDepthCap); err != nil {
		return nil, err
	}
	computing := time.Now()
	selected, err := h.server.projectDeliverySelection(ctx, read.pop)
	if err != nil {
		return nil, err
	}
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

// asReaderOf answers the context that a view is read in, and whether it reads with the access that its reader was
// subscribed with. That holds while nothing is restricted, where every reader sees every row and a read of each one's
// access would say no more. Otherwise each snapshot reads the reader's access again.
func (h *deliveryHub) asReaderOf(ctx context.Context, spec deliveryLiveSpec) (context.Context, bool) {
	if spec.reader == nil || spec.reader.Viewer == nil {
		return ctx, false
	}
	reader := *spec.reader
	kept := false
	if spec.shared() {
		var viewer model.Viewer
		if viewer, kept = h.server.keptViewer(reader); kept {
			reader.Viewer = &viewer
		}
	}
	ctx = socketReaderContext(ctx, reader)
	if kept {
		ctx = withReadViewer(ctx, &lazyViewer{caller: reader, viewer: *reader.Viewer, held: true})
	}
	return h.server.requestContext(ctx), kept
}

func (h *deliveryHub) expire(g *hubGeneration, view *deliveryView) {
	started := time.Now()
	h.mu.Lock()
	view.computing = true
	spec, settings, pop, pipe := view.spec, view.settings, view.pop, view.pipe
	h.mu.Unlock()
	h.note(deliveryHubNote{what: "recompute begin", view: spec.key, cause: deliveryCauseExpiry})

	now := h.clock.Now()
	ctx, _ := h.asReaderOf(g.readContext(), spec)
	if spec.classes().reads == viewReadsDelivery {
		ctx = deliveryViewContext(ctx)
	}
	var times deliveryRecomputeTimes
	computing := time.Now()
	var body any
	var from, at, expiry time.Time
	var err error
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
		selected, err = h.server.projectDeliverySelection(ctx, narrowed)
		if err == nil {
			body = deliveryLiveCompute(spec.kind, settings, selected, from, now, now)
		}
		expiry = nextExpiry(narrowed, spec.days(), now)
		prs, runs = len(narrowed.prs), len(narrowed.applyRuns)+len(narrowed.windowRuns)
	}
	times.compute = time.Since(computing)
	encoding := time.Now()
	var encoded deliveryLiveEncoded
	var revision time.Duration
	if err == nil {
		body, err = h.server.projectLiveDeliveryAnswer(ctx, body)
	}
	if err == nil {
		encoded, revision, err = encodeDeliveryBody(spec.kind, body)
	}
	times.encode, times.revision = time.Since(encoding)-revision, revision

	h.mu.Lock()
	view.computing = false
	sent := 0
	switch {
	case g.views[spec.key] != view:
	case err != nil:
		slog.Warn("dispatch: delivery live expiry failed; retrying", "view", spec.kind, "error", err)
		h.markDirtyLocked(g, view, now, deliveryMarkRetry)
		view.notBefore = now.Add(deliveryLiveRetry)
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

func (h *deliveryHub) finishRecompute(spec deliveryLiveSpec, cause string, started time.Time, prs, runs, subscribers, sent int, times deliveryRecomputeTimes, marks map[string]int) {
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

func (h *deliveryHub) sendLocked(g *hubGeneration, view *deliveryView) int {
	sent := 0
	for sub := range view.subs {
		if h.answerLocked(g, sub) {
			sent++
		}
	}
	return sent
}

func (h *deliveryHub) sendCheckedLocked(g *hubGeneration, view *deliveryView, checks []legionSubCheck, now time.Time) int {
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

func (h *deliveryHub) joinedUncheckedLocked(g *hubGeneration, sub *deliverySub, checked map[*deliverySub]bool, now time.Time) bool {
	if sub.view.spec.classes().reads != viewReadsLegion || checked[sub] {
		return false
	}
	h.markDirtyLocked(g, sub.view, now, deliveryCauseSubscribe)
	return true
}

func (h *deliveryHub) answerLocked(g *hubGeneration, sub *deliverySub) bool {
	sent := h.answerBodyLocked(sub)
	if sub.needsVerdict {
		sub.needsVerdict = false
		if g.known && !callerIsRestricted(sub.caller) {
			verdict := g.sent
			if sub.view.hasUnfetchable {
				verdict.unfetchable = sub.view.unfetchable
			}
			h.sendFreshnessForViewer(sub, g.freshnessFrameLocked(verdict), true)
		}
	}
	return sent
}

func (view *deliveryView) tellUnreadLocked() int {
	sent := 0
	for sub := range view.subs {
		if sub.tellUnreadLocked() {
			sent++
		}
	}
	return sent
}

// tellUnreadLocked tells a page that waits for a snapshot, once, that its view could not be read. A read that fails is
// tried again for ever, so without this a page whose read never works would wait with no sign of it, and one that was
// refused before would go on showing a refusal that may no longer hold. The page stays subscribed, and the first read
// that works sends it the snapshot.
func (sub *deliverySub) tellUnreadLocked() bool {
	if !sub.needsSnapshot || sub.toldUnread {
		return false
	}
	sub.conn.Send(liveRefusal(sub.id, apicode.InternalError.V1Name(), unreadLiveViewMessage))
	sub.told, sub.toldUnread = false, true
	return true
}

func (h *deliveryHub) answerBodyLocked(sub *deliverySub) bool {
	view := sub.view
	sub.told, sub.toldUnread = false, false
	if sub.needsSnapshot {
		h.sendForViewer(sub, view.body.snapshot(sub.id, view.wireSeq, view.changedAt))
		sub.revs, sub.needsSnapshot = view.body.revs, false
		return true
	}
	delta, changed := diffDeliveryBody(*view.body, sub.revs)
	if !changed {
		return false
	}
	delta.Sub, delta.Seq, delta.ChangedAt = sub.id, strconv.FormatInt(view.wireSeq, 10), view.changedAt
	h.sendForViewer(sub, delta)
	sub.revs = view.body.revs
	return true
}

func (s *server) projectLiveDeliveryAnswer(ctx context.Context, body any) (any, error) {
	switch answer := body.(type) {
	case deliveryTimelineWithMeasures:
		return s.projectDeliveryTimeline(ctx, answer)
	case deliveryMeasuresResponse:
		return s.projectDeliveryMeasures(ctx, answer)
	case deliveryPipelineResponse:
		return s.projectDeliveryPipeline(ctx, answer)
	default:
		return body, nil
	}
}
