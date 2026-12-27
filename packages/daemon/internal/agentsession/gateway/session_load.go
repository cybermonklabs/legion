package gateway

import (
	"context"
	"errors"
	"io"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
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
	replay, start, err := c.g.log.OpenReplay(ctx, sid, afterSeq)
	if err != nil {
		return acp.LoadSessionResponse{}, logError(sid, err)
	}
	defer replay.Close()
	r := c.newReplay(sid)
	if start.Checkpoint != nil {
		if err := r.checkpoint(ctx, *start.Checkpoint); err != nil {
			return acp.LoadSessionResponse{}, err
		}
	}
	for {
		ev, err := replay.Next(ctx)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return acp.LoadSessionResponse{}, logError(sid, err)
		}
		if err := r.event(ctx, ev); err != nil {
			return acp.LoadSessionResponse{}, err
		}
	}
	c.stream(sid, start.Head.HeadSeq+1)
	resp := acp.LoadSessionResponse{}
	result := legionacp.LoadResult{HeadSeq: start.Head.HeadSeq, FromCheckpoint: start.Checkpoint != nil}
	if start.Head.QuarantineReason != "" && start.Head.UnreadableAt > 0 {
		result.ReplayStoppedAt = start.Head.UnreadableAt
	}
	if err := resp.Meta.Set(legionacp.KeyLoad, result); err != nil {
		return acp.LoadSessionResponse{}, err
	}
	return resp, nil
}
