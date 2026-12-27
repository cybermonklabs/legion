package gateway

import (
	"context"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

func (c *conn) LoadSession(ctx context.Context, params acp.LoadSessionRequest) (_ acp.LoadSessionResponse, err error) {
	defer c.asRefusal(&err)
	actor, err := c.actorOf(params.Meta)
	if err != nil {
		return acp.LoadSessionResponse{}, actorError(string(params.SessionId), actor, err)
	}
	sid, err := sessionID(params.SessionId)
	if err != nil {
		return acp.LoadSessionResponse{}, err
	}
	var afterSeq *int64
	if err := metaValue(params.Meta, legionacp.KeyAfterSeq, &afterSeq); err != nil {
		return acp.LoadSessionResponse{}, err
	}
	if err := c.g.log.Permit(ctx, sid, actor, access.Read); err != nil {
		return acp.LoadSessionResponse{}, logError(sid, err)
	}
	snap, err := c.g.log.Load(ctx, sid)
	if stop := snap.Head.UnreadableAt; stop > 0 {
		r := c.newReplay(sid)
		next := int64(1)
		if afterSeq != nil && *afterSeq >= 0 && *afterSeq < stop {
			next = *afterSeq + 1
		}
		for next < stop {
			events, err := c.g.log.Range(ctx, sid, next, min(next+pageSize, stop)-1)
			if err != nil {
				return acp.LoadSessionResponse{}, logError(sid, err)
			}
			if len(events) == 0 {
				break
			}
			for _, ev := range events {
				if err := r.event(ctx, ev); err != nil {
					return acp.LoadSessionResponse{}, err
				}
				next = ev.Seq + 1
			}
		}
		c.stream(sid, snap.Head.HeadSeq+1)
		resp := acp.LoadSessionResponse{}
		if err := resp.Meta.Set(legionacp.KeyLoad, legionacp.LoadResult{HeadSeq: snap.Head.HeadSeq, ReplayStoppedAt: stop}); err != nil {
			return acp.LoadSessionResponse{}, err
		}
		return resp, nil
	}
	if err != nil {
		return acp.LoadSessionResponse{}, logError(sid, err)
	}
	replay := replayPlan(snap, afterSeq)
	r := c.newReplay(sid)
	if replay.checkpoint != nil {
		if err := r.checkpoint(ctx, *replay.checkpoint); err != nil {
			return acp.LoadSessionResponse{}, err
		}
	}
	for _, ev := range replay.events {
		if err := r.event(ctx, ev); err != nil {
			return acp.LoadSessionResponse{}, err
		}
	}
	c.stream(sid, snap.Head.HeadSeq+1)
	resp := acp.LoadSessionResponse{}
	if err := resp.Meta.Set(legionacp.KeyLoad, legionacp.LoadResult{HeadSeq: snap.Head.HeadSeq, FromCheckpoint: replay.checkpoint != nil}); err != nil {
		return acp.LoadSessionResponse{}, err
	}
	return resp, nil
}

type replay struct {
	checkpoint *event.Event
	events     []event.Event
}

func replayPlan(snap sessionlog.Snapshot, afterSeq *int64) replay {
	covers := int64(0)
	if snap.Checkpoint != nil {
		if cp, err := event.Decode[event.Checkpoint](snap.Checkpoint.Body); err == nil {
			covers = cp.CoversToSeq
		}
	}
	if afterSeq != nil && *afterSeq >= covers {
		var evs []event.Event
		for _, ev := range snap.Tail {
			if ev.Seq > *afterSeq && ev.Kind != event.KindCheckpoint {
				evs = append(evs, ev)
			}
		}
		return replay{events: evs}
	}
	var evs []event.Event
	for _, ev := range snap.Tail {
		if ev.Kind != event.KindCheckpoint {
			evs = append(evs, ev)
		}
	}
	return replay{checkpoint: snap.Checkpoint, events: evs}
}
