package api

import (
	"context"
	"log"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	for {
		for h.runDue(g) {
		}
		now := h.clock.Now()
		h.mu.Lock()
		h.judgeLocked(g, now)
		next, ok := h.nextWakeLocked(g, now)
		h.mu.Unlock()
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
	}
	if g.known && g.fresh.lastReconcileAt != nil {
		if crossing := g.fresh.lastReconcileAt.Add(deliveryStaleAfter).Add(time.Nanosecond); crossing.After(now) {
			consider(crossing)
		}
	}
	return next, !next.IsZero()
}

// deliveryViewRead is one recompute's read and compute, how long each of its stages took, and
// the marks it took over from the view (deliveryView.marks), by what made them.
type deliveryViewRead struct {
	seq               int64
	changedAt         *time.Time
	settings          delivery.DeliverySettings
	pop               deliveryPopulation
	from              time.Time
	body              deliveryLiveEncoded
	expiry            time.Time
	issues, ancestors map[string]struct{}
	sessions          map[string]string
	prs, runs         int
	unfetchable       int
	times             deliveryRecomputeTimes
	marks             map[string]int
}

// recompute answers one dirty view from a fresh read: the newest change position first, which
// takes over every mark made until then (read), so a change committed during the read lands past
// it and marks the view again; then the GET route's population read, the ancestors of the issues
// it names, and the pure compute. A legion view then reads again, after its board, the projects
// each sub's caller sees (recheckLegionSubs), and holds each sub to them before it answers any
// (holdLegionSubsLocked), so a sub whose caller lost the board's project before that read is sent
// no frame of what the read found. It sends each sub the delta against what it holds (a snapshot
// to a sub with none), or the refusal its read answered (viewReads.refusal) to a sub not yet told.
func (h *deliveryHub) recompute(g *hubGeneration, view *deliveryView, cause string) {
	started := time.Now()
	h.mu.Lock()
	view.computing = true
	spec, epoch, heard := view.spec, g.epoch, g.heard
	checks := view.legionSubsLocked()
	h.mu.Unlock()
	h.note(deliveryHubNote{what: "recompute begin", view: spec.key, cause: cause})

	read, err := h.read(g, view, spec, epoch)
	if err == nil {
		err = h.recheckLegionSubs(g.readContext(), checks)
	}
	h.note(deliveryHubNote{what: "recompute read", view: spec.key, cause: cause, through: read.seq})

	now := h.clock.Now()
	classes := spec.classes()
	code, message, refused := classes.reads.refusal(err)
	h.mu.Lock()
	view.computing, view.readingSeq = false, 0
	if err == nil {
		h.holdLegionSubsLocked(g, view, checks, now)
	}
	sent := 0
	switch {
	case g.views[spec.key] != view:
	case refused:
		view.body, view.expiry, view.seq = nil, time.Time{}, read.seq
		for sub := range view.subs {
			if !sub.told {
				sub.conn.Send(liveRefusal(sub.id, code, message))
				sub.told = true
				sent++
			}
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
		view.settings, view.pop, view.readFrom = read.settings, read.pop, read.from
		view.body, view.seq, view.changedAt = &read.body, read.seq, read.changedAt
		view.from, view.expiry = read.from, read.expiry
		view.issues, view.ancestors, view.sessions = read.issues, read.ancestors, read.sessions
		sending := time.Now()
		if spec.kind == legionBoardView {
			sent = h.sendCheckedLocked(g, view, checks, now)
		} else {
			sent = h.sendLocked(g, view)
		}
		read.times.diff = time.Since(sending)
		if classes.reads != viewReadsDelivery {
			break
		}
		if !g.known {
			kept := g.fresh
			g.fresh = deliveryFreshnessHeard{
				lastEventAt: read.settings.LastEventAt, lastReconcileAt: read.settings.LastReconcileAt,
				lastError: freshnessError(read.settings.LastError), unfetchable: read.unfetchable,
			}
			g.sent, g.known = g.verdictLocked(now), true
			if g.heard != heard {
				g.fresh.lastEventAt, g.fresh.lastReconcileAt, g.fresh.lastError = kept.lastEventAt, kept.lastReconcileAt, kept.lastError
				h.judgeLocked(g, now)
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

// read is recompute's read and compute, outside the hub's lock, on g's context. Once it holds the
// newest change position it takes over the view's marks, under the lock: every change, event and
// subscribe that marked the view until then was committed before the reads that follow, which
// answer it, so it clears dirty, and from there a change at or before the position marks nothing
// (readingSeq) while what the intake hears about the view is kept for recompute to judge the
// read's answer by (reading, recheckHeardLocked). A reset of the change log since the recompute
// began leaves dirty set: the position may name the old log, so the marks are taken over only
// while the generation stands at the epoch the recompute read.
func (h *deliveryHub) read(g *hubGeneration, view *deliveryView, spec deliveryLiveSpec, epoch int64) (deliveryViewRead, error) {
	ctx, pool := g.readContext(), h.server.deps.Store.Pool
	classes := spec.classes()
	var read deliveryViewRead
	started := time.Now()
	if spec.reader != nil {
		if current := h.server.socketAccess.Epoch(); spec.readerEpoch != current {
			reader := *spec.reader
			viewer, err := h.server.viewerOf(ctx, reader)
			if err != nil {
				return read, err
			}
			reader.Viewer = &viewer
			spec.reader, spec.readerEpoch = &reader, current
		}
		ctx = model.WithSocketReader(ctx, *spec.reader)
	}
	head, err := delivery.ChangesHead(ctx, pool)
	read.times.read = time.Since(started)
	if err != nil {
		return read, err
	}
	read.seq, read.changedAt = head.Seq, head.At
	h.note(deliveryHubNote{what: "recompute position", view: spec.key, through: read.seq})
	h.mu.Lock()
	view.readingSeq, view.reading = read.seq, true
	view.spec.reader, view.spec.readerEpoch = spec.reader, spec.readerEpoch
	if g.epoch == epoch {
		view.dirty, view.immediate = false, false
		read.marks, view.marks = view.marks, nil
	}
	h.mu.Unlock()
	now := h.clock.Now()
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

func (h *deliveryHub) readLegionBoardView(ctx context.Context, spec deliveryLiveSpec, now time.Time, read *deliveryViewRead) (any, error) {
	if _, err := h.server.loadProject(ctx, h.server.deps.Store.Pool, spec.project); err != nil {
		return nil, err
	}
	board, err := h.server.readLegionBoard(ctx, spec.project, spec.visible, now)
	if err != nil {
		return nil, err
	}
	computing := time.Now()
	read.issues = board.issueKeys()
	body := legionBoardCompute(board, now)
	read.times.compute = time.Since(computing)
	read.times.board = board.times
	return body, nil
}

func (h *deliveryHub) readLegionIssueView(ctx context.Context, spec deliveryLiveSpec, now time.Time, read *deliveryViewRead) (any, error) {
	answer, err := h.server.readLegionIssue(ctx, spec.issue, nil)
	if err != nil {
		return nil, err
	}
	return answer, nil
}

func (h *deliveryHub) readDeliveryView(ctx context.Context, spec deliveryLiveSpec, now time.Time, read *deliveryViewRead) (any, error) {
	pool := h.server.deps.Store.Pool
	var err error
	if read.settings, err = delivery.GetSettings(ctx, pool); err != nil {
		return nil, err
	}
	from, to := spec.from, spec.to
	if spec.preset > 0 {
		from, to = now.Add(-spec.days()), now
	}
	if read.pop, err = h.server.readDeliveryPopulation(ctx, read.settings, from, to, spec.query); err != nil {
		return nil, err
	}
	read.issues = map[string]struct{}{}
	read.sessions = map[string]string{}
	name := func(issue *string, sessions []string) {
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
	body := deliveryTimelineCompute(read.settings, read.pop, from, to)
	if spec.preset > 0 {
		read.expiry = nextExpiry(read.pop, spec.days(), now)
	}
	read.from = from
	read.prs, read.runs = len(read.pop.prs), len(read.pop.applyRuns)
	read.unfetchable = read.pop.unfetchable
	read.times.compute = time.Since(computing)
	return body, nil
}

func (h *deliveryHub) expire(g *hubGeneration, view *deliveryView) {
	started := time.Now()
	h.mu.Lock()
	view.computing = true
	spec, settings, pop := view.spec, view.settings, view.pop
	h.mu.Unlock()
	h.note(deliveryHubNote{what: "recompute begin", view: spec.key, cause: deliveryCauseExpiry})

	now := h.clock.Now()
	var times deliveryRecomputeTimes
	computing := time.Now()
	from := now.Add(-spec.days())
	narrowed := pop.narrowedTo(settings, from)
	body := deliveryTimelineCompute(settings, narrowed, from, now)
	expiry := nextExpiry(narrowed, spec.days(), now)
	prs, runs := len(narrowed.prs), len(narrowed.applyRuns)
	times.compute = time.Since(computing)
	encoding := time.Now()
	encoded, revision, err := encodeDeliveryBody(spec.kind, body)
	times.encode, times.revision = time.Since(encoding)-revision, revision

	h.mu.Lock()
	view.computing = false
	sent := 0
	switch {
	case g.views[spec.key] != view:
	case err != nil:
		slog.Error("dispatch: delivery live expiry could not encode its body", "view", spec.kind, "error", err)
		view.expiry = time.Time{}
	default:
		view.body, view.from, view.expiry = &encoded, from, expiry
		sending := time.Now()
		sent = h.sendLocked(g, view)
		times.diff = time.Since(sending)
	}
	subscribers := len(view.subs)
	h.mu.Unlock()
	h.finishRecompute(spec, deliveryCauseExpiry, started, prs, runs, subscribers, sent, times, map[string]int{deliveryCauseExpiry: 1})
}

// deliveryRecomputeTimes is how long each stage of one recompute took, which its log line
// carries (finishRecompute), so a run whose recomputes slowed says which stage the time went to:
//
//   - read, the database reads: the change position and the kind's own reads, with what the kind
//     does between them (the board's placing of its cards, and its reads of the event store's
//     numbers);
//   - compute, the body built from what was read, and what the hub keeps of it beside the body
//     (the issues an event marks the view by, the next expiry);
//   - encode, the body's JSON encoding and its reading back into the list items, map entries,
//     counts and fields a delta sends (encodeDeliveryBody), but for their revisions;
//   - revision, the revisions of those (deliveryLiveRevision, deliveryLiveRevisionWithout), the
//     timeline's maps and lists among them;
//   - diff, the send to every subscriber of its snapshot or of its delta against the revisions
//     it holds (sendLocked), each built and queued on its connection.
//
// board is the parts of a Legion board's read, inside the read stage (legionBoardReadTimes),
// and 0 for every other kind.
//
// A stage the recompute did not run is 0: an expiry reads nothing, a failed read encodes nothing,
// and a refused or failed read sends no subscriber a body. The hub's lock and its test notes are
// in no stage, so the stages sum to a little less than the recompute's elapsed time.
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

// sendLocked answers every sub of view from its body, and counts the frames it sent.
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
	checked := make(map[*deliverySub]bool, len(checks))
	for _, check := range checks {
		checked[check.sub] = true
	}
	sent := 0
	for sub := range view.subs {
		if !checked[sub] {
			h.markDirtyLocked(g, view, now, deliveryCauseSubscribe)
			continue
		}
		if h.answerLocked(g, sub) {
			sent++
		}
	}
	return sent
}

func (h *deliveryHub) answerLocked(g *hubGeneration, sub *deliverySub) bool {
	sent := h.answerBodyLocked(sub)
	if sub.needsVerdict {
		sub.needsVerdict = false
		if g.known {
			sub.conn.Send(g.freshnessFrameLocked(g.sent))
		}
	}
	return sent
}

func (h *deliveryHub) answerBodyLocked(sub *deliverySub) bool {
	view := sub.view
	sub.told = false
	if sub.needsSnapshot {
		sub.conn.Send(view.body.snapshot(sub.id, view.seq, view.changedAt))
		sub.revs, sub.needsSnapshot = view.body.revs, false
		return true
	}
	delta, changed := diffDeliveryBody(*view.body, sub.revs)
	if !changed {
		return false
	}
	delta.Sub, delta.Seq, delta.ChangedAt = sub.id, strconv.FormatInt(view.seq, 10), view.changedAt
	sub.conn.Send(delta)
	sub.revs = view.body.revs
	return true
}
