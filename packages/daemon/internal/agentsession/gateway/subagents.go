package gateway

import (
	"context"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

func (c *conn) announceChildren(ctx context.Context, parent uuid.UUID, live bool) error {
	if !c.clientCaps().Subagents {
		return nil
	}
	children, err := c.g.log.Children(ctx, parent)
	if err != nil {
		return logError(parent, err)
	}
	for _, child := range children {
		if !c.markAnnounced(child) {
			continue
		}
		head, err := c.g.log.Head(ctx, child)
		if err != nil && head.QuarantineReason == "" {
			return logError(child, err)
		}
		state := acp.StateUpdate{Idle: &acp.StateUpdateIdle{None: &acp.StateUpdateIdleNone{}}}
		if head.OpenTurn > 0 {
			state = acp.StateUpdate{Running: &acp.StateUpdateRunning{}}
		}
		u := &acp.SessionSubagentUpdate{
			SessionId:    acp.SessionId(child.String()),
			Title:        acp.PatchSet(head.Spec.Agent),
			Capabilities: acp.PatchSet(acp.SubagentSessionCapabilities{Cancel: &acp.SessionCancelCapabilities{}}),
			State:        acp.PatchSet(state),
		}
		if err := c.sendUpdate(ctx, parent, acp.SessionUpdate{SubagentUpdate: u}, updateMeta{}); err != nil {
			return err
		}
		next := head.HeadSeq + 1
		if live {
			next = 1
		}
		c.openStream(child, next, parent)
	}
	return nil
}

func (c *conn) markAnnounced(child uuid.UUID) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.announced[child] {
		return false
	}
	if c.announced == nil {
		c.announced = map[uuid.UUID]bool{}
	}
	c.announced[child] = true
	return true
}

func (s *stream) childState(ctx context.Context, ev event.Event) {
	if s.parent == uuid.Nil {
		return
	}
	var state acp.StateUpdate
	switch ev.Kind {
	case event.KindTurnStarted:
		state.Running = &acp.StateUpdateRunning{}
	case event.KindTurnEnded:
		end, err := event.Decode[event.TurnEnded](ev.Body)
		if err != nil {
			return
		}
		state.Idle = idleState(end.Code)
	default:
		return
	}
	u := &acp.SessionSubagentUpdate{SessionId: acp.SessionId(s.sid.String()), State: acp.PatchSet(state)}
	if err := s.c.sendUpdate(ctx, s.parent, acp.SessionUpdate{SubagentUpdate: u}, updateMeta{}); err != nil && ctx.Err() == nil {
		s.c.g.opts.Logger.Warn("gateway: send a subagent's state", "session", s.parent, "child", s.sid, "error", err)
	}
}

func idleState(code event.TurnCode) *acp.StateUpdateIdle {
	switch reason, _ := legionacp.StopReason(string(code)); reason {
	case acp.StopReasonMaxTokens:
		return &acp.StateUpdateIdle{MaxTokens: &acp.StateUpdateIdleMaxTokens{}}
	case acp.StopReasonMaxTurnRequests:
		return &acp.StateUpdateIdle{MaxTurnRequests: &acp.StateUpdateIdleMaxTurnRequests{}}
	case acp.StopReasonRefusal:
		return &acp.StateUpdateIdle{Refusal: &acp.StateUpdateIdleRefusal{}}
	case acp.StopReasonCancelled:
		return &acp.StateUpdateIdle{Cancelled: &acp.StateUpdateIdleCancelled{}}
	}
	return &acp.StateUpdateIdle{EndTurn: &acp.StateUpdateIdleEndTurn{}}
}
