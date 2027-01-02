package core

import (
	"context"
	"log"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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

func (h *DeliveryHub) recompute(g *hubGeneration, view *deliveryView, cause string) {
	started := time.Now()
	h.mu.Lock()
	spec := view.spec
	h.mu.Unlock()
	h.hooks.Note(deliveryHubNote{What: "recompute begin", View: spec.key, Cause: cause})

	read, err := h.read(g, view, spec)
	h.hooks.Note(deliveryHubNote{What: "recompute read", View: spec.key, Cause: cause})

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
	view.computing = false
	h.holdSubsLocked(g, view, checked, now)
	sent := 0
	switch {
	case g.views[spec.key] != view:
	case refused:
		view.body = nil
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
		view.body, view.issues, view.ancestors = &read.Body, read.Issues, read.Ancestors
		sending := time.Now()
		sent = h.sendLocked(g, view, checked, now)
		read.Times.Diff = time.Since(sending)
	}
	h.recheckHeardLocked(g, view, now)
	subscribers := len(view.subs)
	h.mu.Unlock()
	h.finishRecompute(spec, cause, started, subscribers, sent, read.Times, read.Marks)
}

func (h *DeliveryHub) read(g *hubGeneration, view *deliveryView, spec deliveryLiveSpec) (deliveryViewRead, error) {
	ctx := g.readContext()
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
	h.hooks.Note(deliveryHubNote{What: "recompute position", View: spec.key})
	h.mu.Lock()
	view.reading = true
	for sub := range view.subs {
		sub.awaitsRead = false
	}
	view.dirty, view.immediate = false, false
	read.Marks, view.marks = view.marks, nil
	h.mu.Unlock()
	now := h.Clock.Now()
	body, err := spec.classes().read(h, ctx, spec, now, &read)
	read.Times.Read = time.Since(started) - read.Times.Compute
	if err != nil {
		return read, err
	}
	started = time.Now()
	read.Body, read.Times.Revision, err = encodeDeliveryBody(spec.kind, body)
	read.Times.Encode = time.Since(started) - read.Times.Revision
	return read, err
}

func (h *DeliveryHub) readLegionBoardView(ctx context.Context, spec deliveryLiveSpec, now time.Time, read *deliveryViewRead) (any, error) {
	ctx, content := spec.heldTo(WithHeldViewer(ctx, *model.ServerViewer)), h.contentPool(spec)
	if _, err := h.Server.LoadProject(ctx, content, spec.project); err != nil {
		return nil, err
	}
	board, err := h.Server.ReadLegionBoard(ctx, content, spec.project, spec.visible, now)
	if err != nil {
		return nil, err
	}
	read.Issues, read.Ancestors = board.IssueKeys(), board.Ancestors()
	computing := time.Now()
	body := LegionBoardCompute(board, now)
	read.Times.Compute = time.Since(computing)
	read.Times.Board = board.Times
	return body, nil
}

func (h *DeliveryHub) readLegionIssueView(ctx context.Context, spec deliveryLiveSpec, now time.Time, read *deliveryViewRead) (any, error) {
	ctx = spec.heldTo(ctx)
	answer, err := h.Server.ReadLegionIssue(ctx, h.contentPool(spec), spec.issue, nil)
	if err != nil {
		return nil, err
	}
	return answer, nil
}

func (h *DeliveryHub) finishRecompute(spec deliveryLiveSpec, cause string, started time.Time, subscribers, sent int, times deliveryRecomputeTimes, marks map[string]int) {
	ms := func(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }
	board := times.Board
	other := times.Read - board.Cards - board.Priority - board.Telemetry
	log.Printf("dispatch: delivery live recompute view=%s cause=%s elapsed_ms=%d subscribers=%d sent=%d read_ms=%.1f compute_ms=%.1f encode_ms=%.1f revision_ms=%.1f diff_ms=%.1f read_cards_ms=%.1f read_priority_ms=%.1f read_telemetry_ms=%.1f read_wait_ms=%.1f read_other_ms=%.1f marks=%s",
		spec.kind, cause, time.Since(started).Milliseconds(), subscribers, sent,
		ms(times.Read), ms(times.Compute), ms(times.Encode), ms(times.Revision), ms(times.Diff),
		ms(board.Cards), ms(board.Priority), ms(board.Telemetry), ms(board.Wait), ms(other),
		recomputeMarks(marks))
	h.hooks.Note(deliveryHubNote{What: "recompute end", View: spec.key, Cause: cause})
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

func (h *DeliveryHub) answerLocked(sub *deliverySub) bool {
	view := sub.view
	sub.told = apicode.Code{}
	if sub.needsSnapshot {
		sub.conn.Send(view.body.Snapshot(sub.id))
		sub.revs, sub.needsSnapshot = view.body.Revs, false
		return true
	}
	delta, changed := diffDeliveryBody(*view.body, sub.revs)
	if !changed {
		return false
	}
	delta.Sub, delta.Seq = sub.id, deliveryLiveSeq
	sub.conn.Send(delta)
	sub.revs = view.body.Revs
	return true
}
