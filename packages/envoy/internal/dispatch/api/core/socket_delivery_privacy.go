package core

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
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
	delivery.OwnerReadsDeliverySettings, delivery.OwnerManagesSessionGroups,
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
	case sub.view.staleEpoch() || sub.needsSnapshot && !sub.told:
		h.answerOwedLocked(g, sub, now)
	}
}

func (h *DeliveryHub) answerOwedLocked(g *hubGeneration, sub *deliverySub, now time.Time) {
	view := sub.view
	switch {
	case view.computing || view.dirty:
		Signal(g.wakeWork)
	case view.body == nil || view.staleEpoch():
		h.markDirtyLocked(g, view, now, deliveryCauseSubscribe)
	default:
		h.answerLocked(g, sub)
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

func (h *DeliveryHub) sendBodyLocked(sub *deliverySub, frame any) {
	socket, ok := sub.conn.(*LiveSocket)
	if !ok {
		sub.conn.Send(frame)
		return
	}
	view := sub.view
	queued := queuedDeliveryFrame{wire: frame, hub: h, sub: sub.id, epoch: sub.readerEpoch, scoped: view.spec.isScopedDelivery()}
	if queued.scoped {
		queued.epoch = view.bodyEpoch
	}
	_, queued.viewer, _ = strings.Cut(view.spec.key, "\x00")
	if _, snapshot := frame.(DeliveryLiveSnapshot); snapshot {
		sub.snapshotEpoch = queued.epoch
	}
	socket.Send(queued)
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

func (socket *LiveSocket) writeDeliveryFrame(ctx context.Context, frame queuedDeliveryFrame) bool {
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
