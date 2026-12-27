package gateway

import (
	"context"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

func (c *conn) CloseSession(ctx context.Context, params acp.CloseSessionRequest) (_ acp.CloseSessionResponse, err error) {
	defer c.asRefusal(&err)
	arrival := arrivalOf(params.Meta)
	defer c.stopSettled(string(params.SessionId), arrival)
	actor, err := c.actorOf(params.Meta)
	if err != nil {
		return acp.CloseSessionResponse{}, actorError(string(params.SessionId), actor, err)
	}
	sid, err := sessionID(params.SessionId)
	if err != nil {
		return acp.CloseSessionResponse{}, err
	}
	var deliveryID string
	if err := metaValue(params.Meta, legionacp.KeyDeliveryID, &deliveryID); err != nil {
		return acp.CloseSessionResponse{}, err
	}
	result, err := c.stop(ctx, actor, legionacp.StopParams{SessionID: sid.String(), Reason: acp.AgentMethodSessionClose, DeliveryID: deliveryID})
	c.stopSettled(string(params.SessionId), arrival)
	if err != nil {
		return acp.CloseSessionResponse{}, err
	}
	outcome, err := c.g.log.WaitStopOutcome(ctx, sid, deliveryID)
	if err != nil {
		return acp.CloseSessionResponse{}, logError(sid, err)
	}
	if err := c.waitStreamThrough(ctx, sid, outcome.CompleteSeq); err != nil {
		return acp.CloseSessionResponse{}, err
	}
	if err := c.awaitPromptAnswers(ctx, sid.String(), arrival); err != nil {
		return acp.CloseSessionResponse{}, err
	}
	if err := c.releaseSubscription(ctx, sid); err != nil {
		return acp.CloseSessionResponse{}, err
	}
	resp := acp.CloseSessionResponse{}
	result.CompleteSeq, result.Migrated = outcome.CompleteSeq, outcome.Migrated
	if err := resp.Meta.Set(legionacp.KeyStop, result); err != nil {
		return acp.CloseSessionResponse{}, err
	}
	return resp, nil
}
func (c *conn) stop(ctx context.Context, actor event.Actor, p legionacp.StopParams) (legionacp.StopResult, error) {
	sid, err := sessionID(acp.SessionId(p.SessionID))
	if err != nil {
		return legionacp.StopResult{}, err
	}
	body := event.StopRequested{DeliveryID: p.DeliveryID, Reason: p.Reason, ReleaseWorkspace: p.ReleaseWorkspace}
	if hook := c.g.opts.beforeStopCommit; hook != nil {
		hook()
	}
	seq, dup, err := c.appendRequest(ctx, sid, actor, event.KindStopRequested, body, sessionlog.AppendOpts{})
	if err != nil {
		return legionacp.StopResult{}, err
	}
	outcome, err := c.g.log.StopOutcome(ctx, sid, p.DeliveryID)
	if err != nil {
		return legionacp.StopResult{}, logError(sid, err)
	}
	return legionacp.StopResult{Seq: seq, Dup: dup, CompleteSeq: outcome.CompleteSeq, Migrated: outcome.Migrated}, nil
}
