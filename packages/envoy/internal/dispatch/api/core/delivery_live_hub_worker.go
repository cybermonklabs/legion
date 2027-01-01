package core

import (
	"context"
	"errors"
	"log"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery/measures"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func (h *DeliveryHub) work(g *hubGeneration) {
	select {
	case <-g.ctx.Done():
		return
	case <-g.ready:
	}
	var reads sync.WaitGroup
	defer reads.Wait()
	var timer HubTimer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for {
		for h.startDue(g, &reads) {
		}
		now := h.judge(g)
		h.mu.Lock()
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
		case <-g.wakeWork:
		}
	}
}

func (h *DeliveryHub) startDue(g *hubGeneration, reads *sync.WaitGroup) bool {
	now := h.Clock.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	if g.reads == viewReadsAtOnce {
		return false
	}
	var due *deliveryView
	var dueAt time.Time
	var cause string
	for _, view := range g.views {
		at, why, ok := view.dueAt()
		if ok && !at.After(now) && (due == nil || at.Before(dueAt)) {
			due, dueAt, cause = view, at, why
		}
	}
	if due == nil {
		return false
	}
	due.computing = true
	g.reads++
	reads.Go(func() {
		if cause == deliveryCauseExpiry {
			h.expire(g, due)
		} else {
			h.recompute(g, due, cause)
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		g.reads--
		Signal(g.wakeWork)
	})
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
	if g.reads < viewReadsAtOnce {
		for _, view := range g.views {
			if at, _, ok := view.dueAt(); ok {
				consider(at)
			}
		}
	}
	if g.known && g.fresh.lastReconcileAt != nil {
		if crossing := g.fresh.lastReconcileAt.Add(deliveryStaleAfter).Add(time.Nanosecond); crossing.After(now) {
			consider(crossing)
		}
	}
	return next, !next.IsZero()
}

type deliveryViewRead struct {
	seq               int64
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
	p0Read            int64
	prs, runs         int
	unfetchable       unfetchableCount
	lastEventAt       *time.Time
	lastError         *string
	times             deliveryRecomputeTimes
	marks             map[string]int
}

func (h *DeliveryHub) recompute(g *hubGeneration, view *deliveryView, cause string) {
	started := time.Now()
	h.mu.Lock()
	spec, epoch, heard := view.spec, g.epoch, g.heard
	h.mu.Unlock()
	h.hooks.note(deliveryHubNote{what: "recompute begin", view: spec.key, cause: cause})

	read, err := h.read(g, view, spec, epoch)
	h.hooks.note(deliveryHubNote{what: "recompute read", view: spec.key, cause: cause, through: read.seq})

	classes := spec.classes()
	code, message, refused := classes.reads.refusal(err)
	var checked checkedSubs
	if err == nil || refused {
		var unchecked error
		if checked, unchecked = h.subViewers(g, view); unchecked != nil {
			err, refused = unchecked, false
		}
	}
	now := h.Clock.Now()
	h.mu.Lock()
	view.computing, view.readingSeq = false, 0
	h.holdSubsLocked(g, view, checked, now)
	h.installP0Locked(g, view, read, now)
	view.p0Heard = nil
	sent := 0
	switch {
	case g.views[spec.key] != view:
	case refused:
		view.body, view.expiry, view.seq = nil, time.Time{}, read.seq
		for sub := range view.subs {
			if sub.awaitsRead || h.joinedUncheckedLocked(g, sub, checked, now) || sub.told == code {
				continue
			}
			sub.conn.Send(LiveRefusal(sub.id, code, message))
			sub.told = code
			sent++
		}
	case err != nil:
		if g.ctx.Err() == nil {
			slog.Warn("dispatch: delivery live recompute failed; retrying", "view", spec.kind, "error", err)
		}
		if !view.dirty {
			view.dirty, view.firstDirty, view.cause = true, now, cause
		}
		view.lastDirty, view.notBefore = now, now.Add(deliveryLiveRetry)
		view.countMark(deliveryMarkRetry)
	default:
		if g.epoch != epoch {
			read.seq, read.changedAt = 0, nil
		}
		view.settings, view.pop, view.pipe, view.readFrom = read.settings, read.pop, read.pipe, read.from
		view.body, view.seq, view.changedAt = &read.body, read.seq, read.changedAt
		view.unfetchable, view.from, view.at, view.expiry = read.unfetchable, read.from, read.at, read.expiry
		view.issues, view.ancestors, view.sessions = read.issues, read.ancestors, read.sessions
		sending := time.Now()
		sent = h.sendLocked(g, view, checked, now)
		read.times.diff = time.Since(sending)
		if classes.reads != viewReadsDelivery {
			break
		}
		if !g.known {
			kept := g.fresh
			g.fresh = deliveryFreshnessHeard{
				lastEventAt: read.lastEventAt, lastReconcileAt: read.settings.LastReconcileAt,
				lastError: read.lastError, unfetchable: read.unfetchable,
			}
			g.sent, g.known = g.verdictLocked(now), true
			if g.heard != heard {
				g.fresh.lastEventAt, g.fresh.lastReconcileAt, g.fresh.lastError = kept.lastEventAt, kept.lastReconcileAt, kept.lastError
				h.judgeLocked(g, now, false)
			}
		} else {
			if read.unfetchable.read > g.fresh.unfetchable.read {
				g.fresh.unfetchable = read.unfetchable
			}
			h.judgeLocked(g, now, false)
		}
	}
	h.recheckHeardLocked(g, view, now)
	subscribers := len(view.subs)
	h.mu.Unlock()
	h.finishRecompute(spec, cause, started, read.prs, read.runs, subscribers, sent, read.times, read.marks)
}

var errViewLeft = errors.New("no subscriber of the live view may be sent its body")

func (h *DeliveryHub) read(g *hubGeneration, view *deliveryView, spec deliveryLiveSpec, epoch int64) (deliveryViewRead, error) {
	ctx, pool := g.readContext(), h.Server.Deps.Store.Pool
	classes := spec.classes()
	var read deliveryViewRead
	started := time.Now()
	if err := h.holdSubs(g, view); err != nil {
		return read, err
	}
	h.mu.Lock()
	left := g.views[spec.key] != view
	h.mu.Unlock()
	if left {
		return read, errViewLeft
	}
	if spec.reader != nil {
		ctx = model.WithSocketReader(ctx, *spec.reader)
	}
	head, err := delivery.ChangesHead(ctx, pool)
	read.times.read = time.Since(started)
	if err != nil {
		return read, err
	}
	read.seq, read.changedAt = head.Seq, head.At
	h.hooks.note(deliveryHubNote{what: "recompute position", view: spec.key, through: read.seq})
	h.mu.Lock()
	view.readingSeq, view.reading = read.seq, true
	for sub := range view.subs {
		sub.awaitsRead = false
	}
	if g.epoch == epoch {
		view.dirty, view.immediate = false, false
		read.marks, view.marks = view.marks, nil
	}
	if classes.unownedP0 {
		g.p0Reads++
		read.p0Read, view.p0Heard = g.p0Reads, map[string]bool{}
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
	now := h.Clock.Now()
	started = time.Now()
	body, err := classes.read(h, ctx, spec, now, &read)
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
	reader := model.ServerViewer
	if spec.reader != nil {
		reader = spec.reader.Viewer
	}
	ctx = WithHeldViewer(ctx, *reader)
	if _, err := h.Server.LoadProject(ctx, h.Server.Deps.Store.Pool, spec.project); err != nil {
		return nil, err
	}
	board, err := h.Server.ReadLegionBoard(ctx, spec.project, spec.visible, now)
	if err != nil {
		return nil, err
	}
	read.issues = board.issueKeys()
	trees := board.reportedTrees()
	climbed := slices.AppendSeq(slices.Sorted(maps.Keys(read.issues)), maps.Keys(trees))
	if read.ancestors, err = delivery.IssueAncestors(ctx, h.Server.Deps.Store.Pool, climbed, ParentDepthCap); err != nil {
		return nil, err
	}
	maps.Copy(read.ancestors, trees)
	computing := time.Now()
	body := LegionBoardCompute(board, now)
	read.times.compute = time.Since(computing)
	read.times.board = board.times
	return body, nil
}

func (h *DeliveryHub) readLegionIssueView(ctx context.Context, spec deliveryLiveSpec, now time.Time, read *deliveryViewRead) (any, error) {
	ctx = spec.heldTo(ctx)
	answer, err := h.Server.ReadLegionIssue(ctx, spec.issue, nil)
	if err != nil {
		return nil, err
	}
	return answer, nil
}

func (read *deliveryViewRead) noteSight(pop deliveryPopulation) {
	read.lastEventAt, read.lastError = read.settings.LastEventAt, read.settings.LastError
	read.settings.LastEventAt = SeenDeliveryEventAt(pop.missesProject, read.lastEventAt)
	read.settings.LastError = SeenDeliveryError(pop.missesProject, read.lastError)
}

func (h *DeliveryHub) readPipelineView(ctx context.Context, spec deliveryLiveSpec, now time.Time, read *deliveryViewRead) (any, error) {
	pool := h.Server.Deps.Store.Pool
	ctx = spec.heldTo(ctx)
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
	read.noteSight(read.pipe.leadTimes)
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
	ctx = spec.heldTo(ctx)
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
	read.noteSight(read.pop)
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
			if read.pop.seesSession(session) {
				read.sessions[session] = delivery.SessionTitle(read.pop.titles, session)
			}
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
	computing := time.Now()
	body := deliveryLiveCompute(spec.kind, read.settings, read.pop, from, to, now)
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
	h.hooks.note(deliveryHubNote{what: "recompute begin", view: spec.key, cause: deliveryCauseExpiry})

	now := h.Clock.Now()
	var times deliveryRecomputeTimes
	computing := time.Now()
	var body any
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
		body = deliveryLiveCompute(spec.kind, settings, narrowed, from, now, now)
		expiry = nextExpiry(narrowed, spec.days(), now)
		prs, runs = len(narrowed.prs), len(narrowed.applyRuns)+len(narrowed.windowRuns)
	}
	times.compute = time.Since(computing)
	encoding := time.Now()
	encoded, revision, err := encodeDeliveryBody(spec.kind, body)
	times.encode, times.revision = time.Since(encoding)-revision, revision

	checked, unchecked := h.subViewers(g, view)
	if unchecked != nil {
		checked.epoch = h.Server.SocketAccess.Epoch()
	}
	h.mu.Lock()
	view.computing = false
	h.holdSubsLocked(g, view, checked, now)
	sent := 0
	switch {
	case g.views[spec.key] != view:
	case err != nil:
		slog.Error("dispatch: delivery live expiry could not encode its body", "view", spec.kind, "error", err)
		view.expiry = time.Time{}
	default:
		view.body, view.from, view.at, view.expiry = &encoded, from, at, expiry
		sending := time.Now()
		sent = h.sendLocked(g, view, checked, now)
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
	h.hooks.note(deliveryHubNote{what: "recompute end", view: spec.key, cause: cause, sent: sent})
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

func (h *DeliveryHub) sendLocked(g *hubGeneration, view *deliveryView, checked checkedSubs, now time.Time) int {
	sent := 0
	for sub := range view.subs {
		if !sub.awaitsRead && !h.joinedUncheckedLocked(g, sub, checked, now) && h.answerLocked(g, sub) {
			sent++
		}
	}
	return sent
}

func (h *DeliveryHub) joinedUncheckedLocked(g *hubGeneration, sub *deliverySub, checked checkedSubs, now time.Time) bool {
	if checked.has(sub) {
		return false
	}
	h.markDirtyLocked(g, sub.view, now, deliveryCauseSubscribe)
	return true
}

func (h *DeliveryHub) answerLocked(g *hubGeneration, sub *deliverySub) bool {
	sent := h.answerBodyLocked(sub)
	misses := g.missesLocked(sub.conn, sub.epoch)
	owed := g.countAnsweredLocked(sub) && misses || sub.needsVerdict
	sub.needsVerdict = false
	if owed && g.known {
		g.sendFreshnessLocked(sub.conn, misses)
	}
	return sent
}

func (sub *deliverySub) position() (seq int64, changedAt *time.Time) {
	if sub.missesProject {
		return 0, nil
	}
	return sub.view.seq, sub.view.changedAt
}

func (h *DeliveryHub) answerBodyLocked(sub *deliverySub) bool {
	view := sub.view
	sub.told = apicode.Code{}
	seq, changedAt := sub.position()
	if sub.needsSnapshot {
		sub.conn.Send(view.body.snapshot(sub.id, seq, changedAt))
		sub.revs, sub.needsSnapshot = view.body.revs, false
		return true
	}
	delta, changed := diffDeliveryBody(*view.body, sub.revs)
	if !changed {
		return false
	}
	delta.Sub, delta.Seq, delta.ChangedAt = sub.id, strconv.FormatInt(seq, 10), changedAt
	sub.conn.Send(delta)
	sub.revs = view.body.revs
	return true
}
