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
	c.announcing.Lock()
	defer c.announcing.Unlock()
	children, err := c.g.log.Children(ctx, parent)
	if err != nil {
		return logError(parent, err)
	}
	for _, child := range children {
		if c.announced(child) {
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
		c.markAnnounced(child)
		next := head.HeadSeq + 1
		if live {
			next = 1
		}
		c.openStream(child, next, parent)
	}
	return nil
}

func (c *conn) announced(child uuid.UUID) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.children[child]
}

func (c *conn) markAnnounced(child uuid.UUID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.children == nil {
		c.children = map[uuid.UUID]bool{}
	}
	c.children[child] = true
}

func (s *stream) announceChildren(ctx context.Context) {
	if err := s.c.announceChildren(ctx, s.sid, true); err != nil && ctx.Err() == nil {
		s.c.g.opts.Logger.Warn("gateway: announce a session's subagents", "session", s.sid, "error", err)
	}
}

func (s *stream) adopt(parent uuid.UUID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.parent == uuid.Nil {
		s.parent = parent
	}
}

func (s *stream) childState(ctx context.Context, ev event.Event) {
	s.mu.Lock()
	parent := s.parent
	s.mu.Unlock()
	if parent == uuid.Nil {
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
	if err := s.c.sendUpdate(ctx, parent, acp.SessionUpdate{SubagentUpdate: u}, updateMeta{}); err != nil && ctx.Err() == nil {
		s.c.g.opts.Logger.Warn("gateway: send a subagent's state", "session", parent, "child", s.sid, "error", err)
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
