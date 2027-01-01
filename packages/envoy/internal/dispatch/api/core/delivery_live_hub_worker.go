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

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
		h.mu.Lock()
		next, ok := g.nextWakeLocked()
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
		h.recompute(g, due, cause)
		h.mu.Lock()
		defer h.mu.Unlock()
		g.reads--
		Signal(g.wakeWork)
	})
	return true
}

func (view *deliveryView) dueAt() (time.Time, string, bool) {
	if view.computing || !view.dirty {
		return time.Time{}, "", false
	}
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

func (g *hubGeneration) nextWakeLocked() (time.Time, bool) {
	var next time.Time
	if g.reads == viewReadsAtOnce {
		return next, false
	}
	for _, view := range g.views {
		if at, _, ok := view.dueAt(); ok && (next.IsZero() || at.Before(next)) {
			next = at
		}
	}
	return next, !next.IsZero()
}

type deliveryViewRead struct {
	seq               int64
	changedAt         *time.Time
	body              deliveryLiveEncoded
	issues, ancestors map[string]struct{}
	times             deliveryRecomputeTimes
	marks             map[string]int
}

func (h *DeliveryHub) recompute(g *hubGeneration, view *deliveryView, cause string) {
	started := time.Now()
	h.mu.Lock()
	spec, epoch := view.spec, g.epoch
	h.mu.Unlock()
	h.hooks.note(deliveryHubNote{what: "recompute begin", view: spec.key, cause: cause})

	read, err := h.read(g, view, spec, epoch)
	h.hooks.note(deliveryHubNote{what: "recompute read", view: spec.key, cause: cause, through: read.seq})

	code, message, refused := liveReadRefusal(err)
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
	sent := 0
	switch {
	case g.views[spec.key] != view:
	case refused:
		view.body, view.seq = nil, read.seq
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
		view.body, view.seq, view.changedAt = &read.body, read.seq, read.changedAt
		view.issues, view.ancestors = read.issues, read.ancestors
		sending := time.Now()
		sent = h.sendLocked(g, view, checked, now)
		read.times.diff = time.Since(sending)
	}
	h.recheckHeardLocked(g, view, now)
	subscribers := len(view.subs)
	h.mu.Unlock()
	h.finishRecompute(spec, cause, started, subscribers, sent, read.times, read.marks)
}

var errViewLeft = errors.New("no subscriber of the live view may be sent its body")

func (h *DeliveryHub) read(g *hubGeneration, view *deliveryView, spec deliveryLiveSpec, epoch int64) (deliveryViewRead, error) {
	ctx, pool := g.readContext(), h.Server.Deps.Store.Pool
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
	h.mu.Unlock()
	now := h.Clock.Now()
	started = time.Now()
	body, err := spec.classes().read(h, ctx, spec, now, &read)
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

type deliveryRecomputeTimes struct {
	read, compute, encode, revision, diff time.Duration
	board                                 legionBoardReadTimes
}

func (h *DeliveryHub) finishRecompute(spec deliveryLiveSpec, cause string, started time.Time, subscribers, sent int, times deliveryRecomputeTimes, marks map[string]int) {
	ms := func(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }
	board := times.board
	other := times.read - board.cards - board.priority - board.telemetry
	log.Printf("dispatch: delivery live recompute view=%s cause=%s elapsed_ms=%d subscribers=%d sent=%d read_ms=%.1f compute_ms=%.1f encode_ms=%.1f revision_ms=%.1f diff_ms=%.1f read_cards_ms=%.1f read_priority_ms=%.1f read_telemetry_ms=%.1f read_wait_ms=%.1f read_other_ms=%.1f marks=%s",
		spec.kind, cause, time.Since(started).Milliseconds(), subscribers, sent,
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

func (h *DeliveryHub) sendLocked(g *hubGeneration, view *deliveryView, checked checkedSubs, now time.Time) int {
	sent := 0
	for sub := range view.subs {
		if !sub.awaitsRead && !h.joinedUncheckedLocked(g, sub, checked, now) && h.answerLocked(sub) {
			sent++
		}
	}
	return sent
}

func (h *DeliveryHub) joinedUncheckedLocked(g *hubGeneration, sub *deliverySub, checked checkedSubs, now time.Time) bool {
	if _, read := checked.readers[sub]; read {
		return false
	}
	h.markDirtyLocked(g, sub.view, now, deliveryCauseSubscribe)
	return true
}

func (sub *deliverySub) position() (seq int64, changedAt *time.Time) {
	if sub.missesProject {
		return 0, nil
	}
	return sub.view.seq, sub.view.changedAt
}

func (h *DeliveryHub) answerLocked(sub *deliverySub) bool {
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
