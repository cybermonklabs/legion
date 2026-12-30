package core

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

func liveReaderKey(reader model.Actor) string {
	if reader.Viewer == nil || access.SeesEveryRow(*reader.Viewer) {
		return ""
	}
	key, _ := json.Marshal(reader.Viewer)
	return string(key) + access.CallerKey(reader)
}

func isLimited(caller model.Actor) bool {
	return caller.Viewer != nil && caller.Viewer.Restricted
}

func (spec deliveryLiveSpec) isScopedDelivery() bool {
	return spec.reader != nil && spec.classes().Reads == viewReadsDelivery
}

func (view *deliveryView) staleEpoch() bool {
	return view.spec.isScopedDelivery() && epochEnded(view.bodyEpoch)
}

func (view *deliveryView) population() *deliveryPopulation {
	if view.spec.kind == deliveryLivePipeline {
		return &view.pipe.leadTimes
	}
	return &view.pop
}

func (view *deliveryView) presentReader() *deliverySub {
	for sub := range view.subs {
		if !epochEnded(sub.readerEpoch) {
			return sub
		}
	}
	return nil
}

var liveViewOwnerRules = []store.OwnerRule{
	store.OwnerReadsAccess, store.OwnerFiltersIssueKeys, store.OwnerReadsRepositoryReferences, store.OwnerReadsIssueInheritance,
	delivery.OwnerReadsDeliverySettings, delivery.OwnerManagesSessionGroups, ownerComparesDeliveryInputs,
}

func (h *DeliveryHub) viewContext(ctx context.Context, spec deliveryLiveSpec) context.Context {
	ctx = store.WithOwnerRules(ctx, "GET "+LiveSocketPattern, liveViewOwnerRules)
	if spec.reader == nil {
		return AsServer(ctx)
	}
	return h.Server.RequestContext(socketReaderContext(ctx, *spec.reader))
}

func (s *Server) projectLiveAnswer(ctx context.Context, answer any) (any, error) {
	switch answer := answer.(type) {
	case deliveryTimelineWithMeasures:
		return s.ProjectDeliveryTimeline(ctx, answer)
	case deliveryMeasuresResponse:
		return s.ProjectDeliveryMeasures(ctx, answer)
	case deliveryPipelineResponse:
		return s.ProjectDeliveryPipeline(ctx, answer)
	default:
		return answer, nil
	}
}

func (h *DeliveryHub) refreshSocketReaders(g *hubGeneration) {
	now := h.Clock.Now()
	h.mu.Lock()
	var pending []*deliverySub
	for _, subs := range g.conns {
		for _, sub := range subs {
			if epochEnded(sub.readerEpoch) && !sub.rereadAt.After(now) {
				pending = append(pending, sub)
			}
		}
	}
	h.mu.Unlock()
	for _, sub := range pending {
		reader, epoch, err := h.presentReaderOf(g.readContext(), sub)
		h.mu.Lock()
		switch {
		case g.conns[sub.conn][sub.id] != sub:
		case err != nil:
			sub.rereadAt = h.Clock.Now().Add(deliveryLiveRetry)
			if g.ctx.Err() == nil {
				slog.Warn("dispatch: delivery live hub could not read what a page's reader sees; retrying", "error", err)
				sub.tellUnreadLocked()
			}
		case !epochEnded(epoch):
			h.renewReaderLocked(g, sub, reader, epoch)
		}
		h.mu.Unlock()
	}
}

func (h *DeliveryHub) presentReaderOf(ctx context.Context, sub *deliverySub) (model.Actor, <-chan struct{}, error) {
	if socket, ok := sub.conn.(*LiveSocket); ok {
		return h.Server.LiveSocketReader(ctx, socket)
	}
	epoch := h.Server.SocketAccess.Epoch()
	viewer, err := h.Server.ViewerOf(ctx, sub.caller)
	reader := sub.caller
	reader.Viewer = &viewer
	return reader, epoch, err
}

func (h *DeliveryHub) renewReaderLocked(g *hubGeneration, sub *deliverySub, reader model.Actor, epoch <-chan struct{}) {
	now := h.Clock.Now()
	spec := sub.view.spec.readAs(reader, *reader.Viewer, epoch)
	switch {
	case spec.classes().Reads == viewReadsDelivery && isLimited(reader):
		h.refuseLocked(sub, apicode.RestrictedMember, limitedDeliveryViewMessage)
		return
	case spec.kind == LegionBoardView && !slices.Contains(reader.Viewer.Sees, spec.project):
		h.refuseLocked(sub, apicode.ProjectNotFound, "project not found")
		return
	}
	sub.caller, sub.readerEpoch, sub.rereadAt = reader, epoch, time.Time{}
	switch {
	case spec.key != sub.view.spec.key:
		g.leaveLocked(sub)
		g.joinLocked(sub, spec)
		sub.needsVerdict = true
		h.answerOwedLocked(g, sub, now)
	case sub.needsSnapshot && !sub.told:
		h.answerOwedLocked(g, sub, now)
	}
}

func (h *DeliveryHub) answerOwedLocked(g *hubGeneration, sub *deliverySub, now time.Time) {
	view := sub.view
	switch {
	case view.computing || view.dirty || view.staleEpoch():
		Signal(g.wakeWork)
	case view.body == nil:
		h.markDirtyLocked(g, view, now, deliveryCauseSubscribe)
	default:
		h.answerLocked(g, sub)
	}
}

func (h *DeliveryHub) proveBodies(g *hubGeneration) {
	h.mu.Lock()
	if g.proveAt.After(h.Clock.Now()) {
		h.mu.Unlock()
		return
	}
	g.proveAt = time.Time{}
	unproven := map[*deliveryView]<-chan struct{}{}
	sessions, pulls, runs, readers := map[string]string{}, map[string]string{}, map[string]string{}, map[string]string{}
	for _, view := range g.views {
		reader := view.presentReader()
		if view.body == nil || view.dirty || !view.staleEpoch() || reader == nil {
			continue
		}
		unproven[view] = reader.readerEpoch
		kept := view.population().inputs
		maps.Copy(sessions, kept.sessions)
		maps.Copy(pulls, kept.pulls)
		maps.Copy(runs, kept.runs)
		maps.Copy(readers, kept.repositories)
	}
	h.mu.Unlock()
	if len(unproven) == 0 {
		return
	}
	ctx, cancel := h.Server.socketReadContext(g.readContext())
	defer cancel()
	present, err := readDeliveryInputs(ctx, h.Server.Deps.Store.Pool, deliveryInputNames{
		sessions: slices.Collect(maps.Keys(sessions)), pulls: slices.Collect(maps.Keys(pulls)),
		runs: slices.Collect(maps.Keys(runs)), readers: slices.Collect(maps.Keys(readers)),
	})
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.Clock.Now()
	if err != nil {
		if g.ctx.Err() == nil {
			slog.Warn("dispatch: delivery live hub could not read what its views rest on; retrying", "views", len(unproven), "error", err)
		}
		g.proveAt = now.Add(deliveryLiveRetry)
		return
	}
	for view, epoch := range unproven {
		switch {
		case view.dirty:
		case !view.population().inputs.sameIn(present):
			h.markDirtyLocked(g, view, now, deliveryCauseSubscribe)
		default:
			view.bodyEpoch = epoch
			h.sendLocked(g, view)
		}
	}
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

func (sub *deliverySub) tellUnreadLocked() bool {
	if !sub.needsSnapshot || sub.toldUnread {
		return false
	}
	sub.conn.Send(LiveRefusal(sub.id, apicode.InternalError, unreadLiveViewMessage))
	sub.told, sub.toldUnread = false, true
	return true
}

func (h *DeliveryHub) missedAccessChange(ctx context.Context, view *deliveryView, spec deliveryLiveSpec) (bool, error) {
	h.mu.Lock()
	callers := make([]model.Actor, 0, len(view.subs))
	for sub := range view.subs {
		if sub.readerEpoch != nil && !epochEnded(sub.readerEpoch) {
			callers = append(callers, sub.caller)
		}
	}
	h.mu.Unlock()
	for _, caller := range callers {
		viewer, err := h.Server.ViewerOf(ctx, caller)
		if err != nil {
			return false, fmt.Errorf("read what a shared view's subscriber sees: %w", err)
		}
		if !spec.answers(caller, viewer) {
			h.Server.SocketAccess.Invalidate()
			return true, nil
		}
		if !viewer.AnyPrivate {
			return false, nil
		}
	}
	return false, nil
}

type queuedDeliveryFrame struct {
	wire   any
	hub    *DeliveryHub
	sub    string
	viewer string
	epoch  <-chan struct{}
	scoped bool
}

func (frame queuedDeliveryFrame) sendTo(conn deliveryLiveConn) {
	if _, socket := conn.(*LiveSocket); !socket {
		conn.Send(frame.wire)
		return
	}
	conn.Send(frame)
}

func (h *DeliveryHub) sendBodyLocked(sub *deliverySub, frame any) {
	spec := sub.view.spec
	queued := queuedDeliveryFrame{wire: frame, hub: h, sub: sub.id, viewer: spec.readerKey(), epoch: sub.readerEpoch, scoped: spec.isScopedDelivery()}
	if queued.scoped {
		queued.epoch = sub.view.bodyEpoch
	}
	if _, snapshot := frame.(DeliveryLiveSnapshot); snapshot {
		sub.snapshotEpoch = queued.epoch
	}
	queued.sendTo(sub.conn)
}

func (h *DeliveryHub) resendSnapshot(socket *LiveSocket, id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	g := h.generation
	if g == nil {
		return
	}
	sub := g.conns[socket][id]
	if sub == nil || sub.snapshotEpoch != nil && !epochEnded(sub.snapshotEpoch) {
		return
	}
	sub.needsSnapshot, sub.needsVerdict = true, true
	if epochEnded(sub.readerEpoch) {
		Signal(g.wakeWork)
		return
	}
	h.answerOwedLocked(g, sub, h.Clock.Now())
}

func (h *DeliveryHub) resendVerdict(socket *LiveSocket) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if g := h.generation; g != nil && g.conns[socket] != nil {
		g.told[socket] = nil
		Signal(g.wakeWork)
	}
}

func (socket *LiveSocket) writeDeliveryFrame(ctx context.Context, frame queuedDeliveryFrame) bool {
	if _, freshness := frame.wire.(DeliveryLiveFreshness); freshness {
		if socket.mayStillRead(ctx, frame) {
			return socket.writeFrame(ctx, frame.wire)
		}
		frame.hub.resendVerdict(socket)
		return true
	}
	_, snapshot := frame.wire.(DeliveryLiveSnapshot)
	if (snapshot || !socket.discarding[frame.sub]) && socket.mayStillRead(ctx, frame) {
		delete(socket.discarding, frame.sub)
		return socket.writeFrame(ctx, frame.wire)
	}
	if socket.discarding == nil {
		socket.discarding = map[string]bool{}
	}
	socket.discarding[frame.sub] = true
	frame.hub.resendSnapshot(socket, frame.sub)
	return true
}

func (socket *LiveSocket) mayStillRead(ctx context.Context, frame queuedDeliveryFrame) bool {
	for epoch := frame.epoch; epochEnded(epoch); {
		if frame.scoped {
			return false
		}
		reader, read, err := frame.hub.Server.LiveSocketReader(poolguard.ForConcurrentWorker(ctx), socket)
		if err != nil || liveReaderKey(reader) != frame.viewer {
			return false
		}
		epoch = read
	}
	return true
}
