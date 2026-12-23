package gateway

import (
	"context"
	"encoding/json"
	"errors"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// metaValue decodes the value of key in meta into v, leaving v as it is when meta has none.
func metaValue(meta acp.Meta, key string, v any) error {
	raw, ok := meta[key]
	if !ok {
		return nil
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return invalidParams("_meta %s: %v", key, err)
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
func (c *conn) HandleExtensionMethod(ctx context.Context, method string, params json.RawMessage) (_ any, err error) {
	if method == legionacp.MethodRewind && !c.canRewind() {
		return nil, methodNotFound(method)
	}
	defer asRefusal(&err)
	var envelope struct {
		Meta      acp.Meta `json:"_meta"`
		SessionID string   `json:"sessionId"`
	}
	if err := decodeParams(params, &envelope); err != nil {
		if _, authErr := c.actorOf(nil); authErr != nil {
			return nil, authErr
		}
		return nil, err
	}
	actor, err := c.actorOf(envelope.Meta)
	if err != nil {
		return nil, actorError(envelope.SessionID, actor, err)
	}
	switch method {
	case legionacp.MethodSubmit:
		var p legionacp.SubmitParams
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		return c.submit(ctx, actor, p, sessionlog.AppendOpts{})
	case legionacp.MethodState:
		var p legionacp.SessionParams
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		return c.state(ctx, actor, p)
	case legionacp.MethodCompact:
		var p legionacp.CompactParams
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		return c.compact(ctx, actor, p)
	case legionacp.MethodHistory:
		var p legionacp.HistoryParams
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		return c.history(ctx, actor, p)
	case legionacp.MethodRewind:
		var p legionacp.RewindParams
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		return c.rewind(ctx, actor, p, envelope.Meta)
	case legionacp.MethodBTW:
		var p legionacp.BTWParams
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		return c.btw(ctx, actor, p)
	case legionacp.MethodSteering:
		var p legionacp.SteeringParams
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		return c.steer(ctx, actor, p)
	case legionacp.MethodClose:
		var p legionacp.CloseParams
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		return c.closeSession(ctx, actor, p)
	case legionacp.MethodWorkspace:
		var p legionacp.WorkspaceParams
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		return c.setWorkspace(ctx, actor, p)
	}
	return nil, methodNotFound(method)
}

func decodeParams(params json.RawMessage, v any) error {
	if err := json.Unmarshal(params, v); err != nil {
		return invalidParams("%v", err)
	}
	return nil
}

func (c *conn) submit(ctx context.Context, actor event.Actor, p legionacp.SubmitParams, opts sessionlog.AppendOpts) (legionacp.SubmitResult, error) {
	sid, err := sessionID(acp.SessionId(p.SessionID))
	if err != nil {
		return legionacp.SubmitResult{}, err
	}
	in, err := promptInput(p.Prompt, p.DeliveryID, p.Wake, p.Source)
	if err != nil {
		return legionacp.SubmitResult{}, err
	}
	c.own(in.DeliveryID)
	seq, dup, err := c.appendPrompt(ctx, ctx, sid, actor, in, opts)
	if err != nil {
		return legionacp.SubmitResult{}, logError(sid, err)
	}
	turn, err := c.turnAt(ctx, sid, seq)
	if err != nil {
		return legionacp.SubmitResult{}, err
	}
	return legionacp.SubmitResult{Seq: seq, Dup: dup, JoinedTurn: turn}, nil
}

// closeSession asks the session's driver to end it: the driver cancels an open turn, ends the
// session, and closes the children it did not start detached.
func (c *conn) closeSession(ctx context.Context, actor event.Actor, p legionacp.CloseParams) (legionacp.Committed, error) {
	sid, err := sessionID(acp.SessionId(p.SessionID))
	if err != nil {
		return legionacp.Committed{}, err
	}
	seq, dup, err := c.appendRequest(ctx, sid, actor, event.KindCloseRequested, event.CloseRequested{DeliveryID: p.DeliveryID, Reason: p.Reason}, sessionlog.AppendOpts{})
	return legionacp.Committed{Seq: seq, Dup: dup}, err
}

// setWorkspace commits the session's workspace from now on; the driver reads it before its next
// tool call.
func (c *conn) setWorkspace(ctx context.Context, actor event.Actor, p legionacp.WorkspaceParams) (legionacp.Committed, error) {
	sid, err := sessionID(acp.SessionId(p.SessionID))
	if err != nil {
		return legionacp.Committed{}, err
	}
	reason := event.WorkspaceReason(p.Reason)
	if reason != event.WorkspaceRelease && reason != event.WorkspacePause {
		return legionacp.Committed{}, invalidParams("workspace reason %q is neither %s nor %s", p.Reason, legionacp.WorkspaceRelease, legionacp.WorkspacePause)
	}
	body := event.WorkspaceSet{DeliveryID: p.DeliveryID, Reason: reason}
	if p.Workspace != nil {
		body.Workspace = &event.WorkspaceRef{ExecutorID: p.Workspace.ExecutorID, Dir: p.Workspace.Dir}
	}
	seq, dup, err := c.appendRequest(ctx, sid, actor, event.KindWorkspaceSet, body, sessionlog.AppendOpts{})
	return legionacp.Committed{Seq: seq, Dup: dup}, err
}

// steer is MethodSteering as a submit of a wake input. With idleBehavior promptRequired the log
// commits it only while the session is busy, under the session row's lock, and nothing when it is
// idle: then the client sends a session/prompt instead.
func (c *conn) steer(ctx context.Context, actor event.Actor, p legionacp.SteeringParams) (legionacp.SteeringResult, error) {
	var steering legionacp.SteeringMeta
	if err := metaValue(p.Meta, legionacp.SteeringKey, &steering); err != nil {
		return legionacp.SteeringResult{}, err
	}
	var opts sessionlog.AppendOpts
	switch steering.IdleBehavior {
	case "":
	case legionacp.IdlePromptRequired:
		opts.IfBusy = true
	default:
		return legionacp.SteeringResult{}, invalidParams("steering idleBehavior %q is not %s", steering.IdleBehavior, legionacp.IdlePromptRequired)
	}
	meta, err := readPromptMeta(p.Meta)
	if err != nil {
		return legionacp.SteeringResult{}, err
	}
	wake := true
	res, err := c.submit(ctx, actor, legionacp.SubmitParams{SessionID: p.SessionID, Prompt: p.Prompt, DeliveryID: meta.deliveryID, Wake: &wake, Source: meta.source}, opts)
	switch {
	case errors.Is(err, sessionlog.ErrIdle):
		return legionacp.SteeringResult{Outcome: legionacp.OutcomePromptRequired, Reason: legionacp.ReasonNoRunningTurn}, nil
	case err != nil:
		return legionacp.SteeringResult{}, err
	case res.JoinedTurn != 0 || opts.IfBusy:
		return legionacp.SteeringResult{Outcome: legionacp.OutcomeInjected}, nil
	}
	return legionacp.SteeringResult{Outcome: legionacp.OutcomeStartedNewTurn}, nil
}

// turnAt is the turn that was running when seq committed, 0 for none. Turns do not overlap, so
// the newest turn event before seq tells it: a start names the running turn, an end or none says
// no turn ran.
func (c *conn) turnAt(ctx context.Context, sid uuid.UUID, seq int64) (int, error) {
	for to := seq - 1; to >= 1; to -= pageSize {
		evs, err := c.g.log.Range(ctx, sid, max(1, to-pageSize+1), to)
		if err != nil {
			return 0, logError(sid, err)
		}
		for i := len(evs) - 1; i >= 0; i-- {
			switch evs[i].Kind {
			case event.KindTurnEnded:
				return 0, nil
			case event.KindTurnStarted:
				started, err := event.Decode[event.TurnStarted](evs[i].Body)
				if err != nil {
					return 0, err
				}
				return started.Turn, nil
			}
		}
	}
	return 0, nil
}

func (c *conn) state(ctx context.Context, actor event.Actor, p legionacp.SessionParams) (legionacp.StateResult, error) {
	sid, err := sessionID(acp.SessionId(p.SessionID))
	if err != nil {
		return legionacp.StateResult{}, err
	}
	if err := c.g.log.Permit(ctx, sid, actor, access.Read); err != nil {
		return legionacp.StateResult{}, logError(sid, err)
	}
	snap, err := c.g.log.Load(ctx, sid)
	if err != nil {
		return legionacp.StateResult{}, logError(sid, err)
	}
	h := snap.Head
	r := legionacp.StateResult{
		SessionID:     sid.String(),
		Owner:         h.Owner.String(),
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
	if h.DefinitionOrigin != "" {
		r.AgentDefinition = &legionacp.DefinitionSource{Origin: h.DefinitionOrigin, Digest: h.DefinitionDigest}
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

func (c *conn) compact(ctx context.Context, actor event.Actor, p legionacp.CompactParams) (legionacp.Committed, error) {
	sid, err := sessionID(acp.SessionId(p.SessionID))
	if err != nil {
		return legionacp.Committed{}, err
	}
	switch method := event.Method(p.Method); method {
	case "", event.MethodShake, event.MethodSoft, event.MethodRemote, event.MethodSnapcompact, event.MethodHandoff, event.MethodNewWindow:
	default:
		return legionacp.Committed{}, invalidParams("compaction method %q is none the harness knows", method)
	}
	seq, dup, err := c.appendRequest(ctx, sid, actor, event.KindCompactRequested, event.CompactRequested{DeliveryID: p.DeliveryID, Method: event.Method(p.Method)}, sessionlog.AppendOpts{})
	return legionacp.Committed{Seq: seq, Dup: dup}, err
}

func (c *conn) history(ctx context.Context, actor event.Actor, p legionacp.HistoryParams) (legionacp.HistoryResult, error) {
	sid, err := sessionID(acp.SessionId(p.SessionID))
	if err != nil {
		return legionacp.HistoryResult{}, err
	}
	if p.From < 1 || p.To < p.From {
		return legionacp.HistoryResult{}, invalidParams("from %d and to %d name no seqs: from is at least 1 and to at least from", p.From, p.To)
	}
	if err := c.g.log.Permit(ctx, sid, actor, access.Read); err != nil {
		return legionacp.HistoryResult{}, logError(sid, err)
	}
	head, err := c.g.log.Head(ctx, sid)
	if err != nil {
		return legionacp.HistoryResult{}, logError(sid, err)
	}
	to := p.From + min(p.To-p.From, legionacp.HistoryPage-1)
	evs, err := sessionlog.HistoryRange(ctx, c.g.log, head, p.From, to)
	if err != nil {
		return legionacp.HistoryResult{}, logError(sid, err)
	}
	abandoned, err := sessionlog.HistoryAbandoned(ctx, c.g.log, head, p.From, to)
	if err != nil {
		return legionacp.HistoryResult{}, logError(sid, err)
	}
	r := legionacp.HistoryResult{Events: make([]legionacp.HistoryEvent, 0, len(evs))}
	for _, ev := range evs {
		record := legionacp.HistoryEvent{Seq: ev.Seq, Kind: string(ev.Kind), At: ev.At, Author: string(ev.Author), Epoch: ev.Epoch, Body: ev.Body, RawSize: len(ev.Raw)}
		if ev.Session != sid {
			record.Session = ev.Session.String()
		}
		for len(abandoned) != 0 && abandoned[0] < ev.Seq {
			abandoned = abandoned[1:]
		}
		record.Abandoned = len(abandoned) != 0 && abandoned[0] == ev.Seq
		if ev.Actor.Kind != "" {
			record.Actor = ev.Actor.String()
			record.Via = ev.Actor.Via
		}
		r.Events = append(r.Events, record)
	}
	if to < min(p.To, head.HeadSeq) {
		r.Next = to + 1
	}
	return r, nil
}
