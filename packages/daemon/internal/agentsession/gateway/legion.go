package gateway

import (
	"context"
	"encoding/json"
	"fmt"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

// metaValue decodes the value of key in meta into v, leaving v as it is when meta has none.
func metaValue(meta acp.Meta, key string, v any) error {
	raw, ok := meta[key]
	if !ok {
		return nil
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return acp.NewInvalidParams(map[string]string{"error": fmt.Sprintf("_meta %s: %v", key, err)})
	}
	return nil
}

// promptMeta is the Legion _meta of a prompt or a steering request.
type promptMeta struct {
	deliveryID string
	wake       *bool
	source     string
}

func readPromptMeta(meta acp.Meta) (promptMeta, error) {
	var m promptMeta
	for key, v := range map[string]any{legionacp.KeyDeliveryID: &m.deliveryID, legionacp.KeyWake: &m.wake, legionacp.KeySource: &m.source} {
		if err := metaValue(meta, key, v); err != nil {
			return promptMeta{}, err
		}
	}
	return m, nil
}

func turnEndedNote(sid uuid.UUID, seq int64, end event.TurnEnded) legionacp.TurnEnded {
	u := end.Usage
	return legionacp.TurnEnded{
		SessionID: sid.String(), Seq: seq, Turn: end.Turn, Code: string(end.Code), Model: end.Model, InputSeqs: end.InputSeqs,
		Usage: legionacp.Usage{Input: u.Input, Output: u.Output, CacheWrite: u.CacheWrite, CacheRead: u.CacheRead, Reasoning: u.Reasoning, CostUSD: u.CostUSD},
	}
}

// HandleExtensionMethod answers the Legion methods and the steering convention, for any session,
// whether or not this connection loaded it.
func (c *conn) HandleExtensionMethod(ctx context.Context, method string, params json.RawMessage) (any, error) {
	if err := c.authorize(); err != nil {
		return nil, err
	}
	switch method {
	case legionacp.MethodSubmit:
		var p legionacp.SubmitParams
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		return c.submit(ctx, p)
	case legionacp.MethodState:
		var p legionacp.SessionParams
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		return c.state(ctx, p)
	case legionacp.MethodCompact:
		var p legionacp.CompactParams
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		return c.compact(ctx, p)
	case legionacp.MethodHistory:
		var p legionacp.HistoryParams
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		return c.history(ctx, p)
	case legionacp.MethodSteering:
		var p legionacp.SteeringParams
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		return c.steer(ctx, p)
	case legionacp.MethodClose:
		var p legionacp.CloseParams
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		return c.closeSession(ctx, p)
	case legionacp.MethodWorkspace:
		var p legionacp.WorkspaceParams
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		return c.setWorkspace(ctx, p)
	}
	return nil, acp.NewMethodNotFound(method)
}

func decodeParams(params json.RawMessage, v any) error {
	if err := json.Unmarshal(params, v); err != nil {
		return acp.NewInvalidParams(map[string]string{"error": err.Error()})
	}
	return nil
}

func (c *conn) submit(ctx context.Context, p legionacp.SubmitParams) (legionacp.SubmitResult, error) {
	sid, err := sessionID(acp.SessionId(p.SessionID))
	if err != nil {
		return legionacp.SubmitResult{}, err
	}
	in, err := promptInput(p.Prompt, p.DeliveryID, p.Wake, p.Source)
	if err != nil {
		return legionacp.SubmitResult{}, err
	}
	c.own(in.DeliveryID)
	seq, dup, err := c.appendInput(ctx, sid, in)
	if err != nil {
		return legionacp.SubmitResult{}, err
	}
	turn, err := c.turnAt(ctx, sid, seq)
	if err != nil {
		return legionacp.SubmitResult{}, err
	}
	return legionacp.SubmitResult{Seq: seq, Dup: dup, JoinedTurn: turn}, nil
}

// closeSession asks the session's driver to end it: the driver cancels an open turn, ends the
// session, and closes the children it did not start detached.
func (c *conn) closeSession(ctx context.Context, p legionacp.CloseParams) (legionacp.Committed, error) {
	if err := c.authorize(); err != nil {
		return legionacp.Committed{}, err
	}
	sid, err := sessionID(acp.SessionId(p.SessionID))
	if err != nil {
		return legionacp.Committed{}, err
	}
	seq, dup, err := c.appendRequest(ctx, sid, event.KindCloseRequested, event.CloseRequested{DeliveryID: p.DeliveryID, Reason: p.Reason})
	return legionacp.Committed{Seq: seq, Dup: dup}, err
}

// setWorkspace commits the session's workspace from now on; the driver reads it before its next
// tool call.
func (c *conn) setWorkspace(ctx context.Context, p legionacp.WorkspaceParams) (legionacp.Committed, error) {
	sid, err := sessionID(acp.SessionId(p.SessionID))
	if err != nil {
		return legionacp.Committed{}, err
	}
	reason := event.WorkspaceReason(p.Reason)
	if reason != event.WorkspaceRelease && reason != event.WorkspacePause {
		return legionacp.Committed{}, acp.NewInvalidParams(map[string]string{"error": fmt.Sprintf("workspace reason %q is neither %s nor %s", p.Reason, legionacp.WorkspaceRelease, legionacp.WorkspacePause)})
	}
	body := event.WorkspaceSet{DeliveryID: p.DeliveryID, Reason: reason}
	if p.Workspace != nil {
		body.Workspace = &event.WorkspaceRef{ExecutorID: p.Workspace.ExecutorID, Dir: p.Workspace.Dir}
	}
	seq, dup, err := c.appendRequest(ctx, sid, event.KindWorkspaceSet, body)
	return legionacp.Committed{Seq: seq, Dup: dup}, err
}

// steer is MethodSteering as a submit of a wake input. With idleBehavior promptRequired it first
// reads whether a turn runs, and commits nothing when none does.
func (c *conn) steer(ctx context.Context, p legionacp.SteeringParams) (legionacp.SteeringResult, error) {
	var steering legionacp.SteeringMeta
	if err := metaValue(p.Meta, legionacp.SteeringKey, &steering); err != nil {
		return legionacp.SteeringResult{}, err
	}
	switch steering.IdleBehavior {
	case "", legionacp.IdlePromptRequired:
	default:
		return legionacp.SteeringResult{}, acp.NewInvalidParams(map[string]string{"error": fmt.Sprintf("steering idleBehavior %q is not %s", steering.IdleBehavior, legionacp.IdlePromptRequired)})
	}
	meta, err := readPromptMeta(p.Meta)
	if err != nil {
		return legionacp.SteeringResult{}, err
	}
	if steering.IdleBehavior == legionacp.IdlePromptRequired {
		sid, err := sessionID(acp.SessionId(p.SessionID))
		if err != nil {
			return legionacp.SteeringResult{}, err
		}
		snap, err := c.g.log.Load(ctx, sid)
		if err != nil {
			return legionacp.SteeringResult{}, logError(sid, err)
		}
		if snap.Head.OpenTurn == 0 {
			return legionacp.SteeringResult{Outcome: legionacp.OutcomePromptRequired, Reason: legionacp.ReasonNoRunningTurn}, nil
		}
	}
	wake := true
	res, err := c.submit(ctx, legionacp.SubmitParams{SessionID: p.SessionID, Prompt: p.Prompt, DeliveryID: meta.deliveryID, Wake: &wake, Source: meta.source})
	if err != nil {
		return legionacp.SteeringResult{}, err
	}
	if res.JoinedTurn != 0 {
		return legionacp.SteeringResult{Outcome: legionacp.OutcomeInjected}, nil
	}
	return legionacp.SteeringResult{Outcome: legionacp.OutcomeStartedNewTurn}, nil
}

// turnAt is the turn that was running when seq committed, 0 for none. Turns do not overlap, so
// the first turn event after seq tells it: an end names the running turn, a start says none ran.
// With no turn event after seq, the head row's open turn is the one.
func (c *conn) turnAt(ctx context.Context, sid uuid.UUID, seq int64) (int, error) {
	for from := seq + 1; ; {
		evs, err := c.g.log.Range(ctx, sid, from, from+pageSize-1)
		if err != nil {
			return 0, logError(sid, err)
		}
		for _, ev := range evs {
			switch ev.Kind {
			case event.KindTurnStarted:
				return 0, nil
			case event.KindTurnEnded:
				end, err := event.Decode[event.TurnEnded](ev.Body)
				if err != nil {
					return 0, err
				}
				return end.Turn, nil
			}
		}
		if len(evs) < pageSize {
			break
		}
		from = evs[len(evs)-1].Seq + 1
	}
	snap, err := c.g.log.Load(ctx, sid)
	if err != nil {
		return 0, logError(sid, err)
	}
	return snap.Head.OpenTurn, nil
}

func (c *conn) state(ctx context.Context, p legionacp.SessionParams) (legionacp.StateResult, error) {
	sid, err := sessionID(acp.SessionId(p.SessionID))
	if err != nil {
		return legionacp.StateResult{}, err
	}
	snap, err := c.g.log.Load(ctx, sid)
	if err != nil {
		return legionacp.StateResult{}, logError(sid, err)
	}
	h := snap.Head
	r := legionacp.StateResult{
		SessionID:     sid.String(),
		State:         string(h.State),
		Agent:         h.Spec.Agent,
		AgentDigest:   h.Spec.AgentDigest,
		Key:           h.Spec.Key,
		Root:          h.Spec.Root.String(),
		Depth:         h.Spec.Depth,
		HeadSeq:       h.HeadSeq,
		CheckpointSeq: h.CheckpointSeq,
		OpenTurn:      h.OpenTurn,
		PendingInputs: h.PendingInputs,
		OpenCalls:     h.OpenCalls,
		LeaseOwner:    h.LeaseOwner,
		LeaseEpoch:    h.Epoch,
		CreatedAt:     h.CreatedAt,
	}
	if h.Spec.Parent != nil {
		r.Parent = h.Spec.Parent.String()
	}
	if !h.ExpiresAt.IsZero() {
		r.LeaseExpires = &h.ExpiresAt
	}
	if w := h.Spec.Workspace; w != nil {
		r.Workspace = &legionacp.WorkspaceRef{ExecutorID: w.ExecutorID, Dir: w.Dir}
	}
	return r, nil
}

func (c *conn) compact(ctx context.Context, p legionacp.CompactParams) (legionacp.Committed, error) {
	sid, err := sessionID(acp.SessionId(p.SessionID))
	if err != nil {
		return legionacp.Committed{}, err
	}
	switch method := event.Method(p.Method); method {
	case "", event.MethodShake, event.MethodSoft, event.MethodRemote, event.MethodSnapcompact, event.MethodHandoff, event.MethodNewWindow:
	default:
		return legionacp.Committed{}, acp.NewInvalidParams(map[string]string{"error": fmt.Sprintf("compaction method %q is none the harness knows", method)})
	}
	seq, dup, err := c.appendRequest(ctx, sid, event.KindCompactRequested, event.CompactRequested{DeliveryID: p.DeliveryID, Method: event.Method(p.Method)})
	return legionacp.Committed{Seq: seq, Dup: dup}, err
}

func (c *conn) history(ctx context.Context, p legionacp.HistoryParams) (legionacp.HistoryResult, error) {
	sid, err := sessionID(acp.SessionId(p.SessionID))
	if err != nil {
		return legionacp.HistoryResult{}, err
	}
	if p.From < 1 || p.To < p.From {
		return legionacp.HistoryResult{}, acp.NewInvalidParams(map[string]string{"error": fmt.Sprintf("from %d and to %d name no seqs: from is at least 1 and to at least from", p.From, p.To)})
	}
	to := min(p.To, p.From+legionacp.HistoryPage-1)
	evs, err := c.g.log.Range(ctx, sid, p.From, to)
	if err != nil {
		return legionacp.HistoryResult{}, logError(sid, err)
	}
	r := legionacp.HistoryResult{Events: make([]legionacp.HistoryEvent, 0, len(evs))}
	for _, ev := range evs {
		r.Events = append(r.Events, legionacp.HistoryEvent{Seq: ev.Seq, Kind: string(ev.Kind), At: ev.At, Author: string(ev.Author), Epoch: ev.Epoch, Body: ev.Body, RawSize: len(ev.Raw)})
	}
	if to < p.To && len(evs) > 0 && evs[len(evs)-1].Seq == to {
		r.Next = to + 1
	}
	return r, nil
}
