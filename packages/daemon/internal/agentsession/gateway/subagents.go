package gateway

import (
	"context"
	"errors"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// Subagent associations are derived from the durable parent relation, not from a tool's
// display text or a claimed sender. The caller has already been authorized on the parent.
func (c *conn) attachSubagents(ctx context.Context, parent uuid.UUID, actor event.Actor, call string, forward bool) error {
	if !c.projectionCaps().subagents {
		return nil
	}
	children, err := c.g.log.Subagents(ctx, parent, call)
	if err != nil {
		return logError(parent, err)
	}
	for _, child := range children {
		if _, err := c.attachSubagent(ctx, parent, child, actor, forward); err != nil {
			return err
		}
	}
	return nil
}

type childAssociation struct {
	parent uuid.UUID
	actor  event.Actor
}

func (c *conn) attachSubagent(ctx context.Context, parent, child uuid.UUID, actor event.Actor, forward bool) (bool, error) {
	// A replay and the live parent pump can discover the same child. Until its announcement
	// has reached the writer, neither path may start its pump or refer to it in a message.
	c.childMu.Lock()
	defer c.childMu.Unlock()
	if known, ok := c.children[child]; ok {
		return known.parent == parent && known.actor == actor, nil
	}
	c.mu.Lock()
	existing := c.streams[child]
	c.mu.Unlock()
	if existing != nil {
		if existing.actor != actor {
			return false, nil
		}
		// Hold state publication from the snapshot through the announcement.
		// Commits after the snapshot still reach the parent in pump order.
		existing.stateMu.Lock()
		defer existing.stateMu.Unlock()
	}
	head, err := c.g.log.Head(ctx, child)
	if errors.Is(err, sessionlog.ErrNoSession) {
		return false, nil
	}
	if err != nil {
		return false, logError(child, err)
	}
	if head.Spec.Parent == nil || *head.Spec.Parent != parent {
		return false, nil
	}
	if err := c.g.log.Permit(ctx, child, actor, access.Read); err != nil {
		if errors.Is(err, sessionlog.ErrForbidden) {
			return false, nil
		}
		return false, logError(child, err)
	}
	snapshotState := forward || existing != nil
	u := &acp.SessionSubagentUpdate{
		SessionUpdate: "subagent_update", SessionId: acp.SessionId(child.String()), Title: acp.PatchSet(head.Spec.Agent),
	}
	if head.Spec.Workspace != nil {
		u.Cwd = acp.PatchSet(head.Spec.Workspace.Dir)
	}
	if head.State == sessionlog.StateOpen && c.g.log.Permit(ctx, child, actor, access.Cancel) == nil {
		u.Capabilities = acp.PatchSet(acp.SubagentSessionCapabilities{Cancel: &acp.SessionCancelCapabilities{}})
	} else if snapshotState {
		u.Capabilities = acp.PatchSet(acp.SubagentSessionCapabilities{})
	}
	next := int64(1)
	if snapshotState {
		next = head.HeadSeq + 1
		if head.OpenTurn != 0 {
			u.State = acp.PatchSet(runningState())
		} else {
			// Bound the lookup to the head used for this subscription. Later
			// turn changes will come from the live stream, not this snapshot.
			end := event.TurnEnded{}
			ev, found, err := c.g.log.Newest(ctx, child, event.KindTurnEnded, head.HeadSeq)
			if err != nil {
				return false, logError(child, err)
			}
			if found {
				end, err = event.Decode[event.TurnEnded](ev.Body)
				if err != nil {
					return false, logError(child, err)
				}
			}
			u.State = acp.PatchSet(idleState(end))
		}
	}
	if err := c.sendUpdate(ctx, parent, acp.SessionUpdate{SubagentUpdate: u}, updateMeta{}); err != nil {
		return false, err
	}
	if c.children == nil {
		c.children = make(map[uuid.UUID]childAssociation)
	}
	c.children[child] = childAssociation{parent: parent, actor: actor}
	if existing != nil {
		existing.stateThrough = head.HeadSeq
	}
	c.streamFor(child, next, actor, parent)
	return true, nil
}

func runningState() acp.StateUpdate {
	return acp.StateUpdate{Running: &acp.StateUpdateRunning{State: "running"}}
}

func idleState(end event.TurnEnded) acp.StateUpdate {
	idle := &acp.StateUpdateIdle{}
	stop, _ := legionacp.StopReason(string(end.Code))
	why := string(stop)
	switch stop {
	case acp.StopReasonCancelled:
		idle.Cancelled = &acp.StateUpdateIdleCancelled{State: "idle", StopReason: why}
	case acp.StopReasonMaxTokens:
		idle.MaxTokens = &acp.StateUpdateIdleMaxTokens{State: "idle", StopReason: why}
	case acp.StopReasonMaxTurnRequests:
		idle.MaxTurnRequests = &acp.StateUpdateIdleMaxTurnRequests{State: "idle", StopReason: why}
	case acp.StopReasonRefusal:
		idle.Refusal = &acp.StateUpdateIdleRefusal{State: "idle", StopReason: why}
	default:
		idle.EndTurn = &acp.StateUpdateIdleEndTurn{State: "idle", StopReason: "end_turn"}
	}
	return acp.StateUpdate{Idle: idle}
}

func (s *stream) announceState(ctx context.Context, ev event.Event, state acp.StateUpdate) {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	parent := s.parent.Load()
	if parent == nil || ev.Seq <= s.stateThrough {
		return
	}
	update := acp.SessionUpdate{SubagentUpdate: &acp.SessionSubagentUpdate{
		SessionUpdate: "subagent_update", SessionId: acp.SessionId(s.sid.String()), State: acp.PatchSet(state),
	}}
	if err := s.c.sendUpdate(ctx, *parent, update, updateMeta{seq: ev.Seq, eventSession: s.sid}); err != nil && ctx.Err() == nil {
		s.c.g.opts.Logger.Warn("gateway: send subagent state", "session", s.sid, "error", err)
	}
}

func (c *conn) inputProjection(ctx context.Context, parent uuid.UUID, actor event.Actor, ev event.Event, in event.Input) ([]acp.SessionUpdate, error) {
	rich := c.projectionCaps().subagents
	if rich && in.Source == event.SourceChildEnd {
		child, err := uuid.Parse(ev.Actor.ID)
		if ev.Actor.Kind != event.ActorSession || err != nil {
			rich = false
		} else {
			attached, err := c.attachSubagent(ctx, parent, child, actor, false)
			if err != nil {
				return nil, err
			}
			rich = attached
		}
	}
	return projectInput(ev, in, rich), nil
}

func (c *conn) attachTaskChild(ctx context.Context, parent uuid.UUID, actor event.Actor, ev event.Event) error {
	if ev.Kind != event.KindToolResult || !c.projectionCaps().subagents {
		return nil
	}
	result, err := event.Decode[event.ToolResult](ev.Body)
	if err != nil || result.CallID == "" {
		return err
	}
	return c.attachSubagents(ctx, parent, actor, result.CallID, false)
}
