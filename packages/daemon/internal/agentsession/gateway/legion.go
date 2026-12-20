package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

// Namespace prefixes every Legion extension, as ACP's extensibility rule asks of a name outside
// the protocol: the reverse-DNS name of a domain Legion's maintainers control
// (https://agentclientprotocol.com/protocol/v1/extensibility). Each _meta field is the key
// Namespace/<field>, each method _Namespace/<method>. Under the key Namespace itself,
// initialize's agentCapabilities._meta states the extensions, and a client's
// clientCapabilities._meta opts in to the Legion notification.
const Namespace = "dev.theorem.legion"

// The Legion methods and notification.
const (
	MethodSubmit    = "_" + Namespace + "/submit"
	MethodState     = "_" + Namespace + "/state"
	MethodCompact   = "_" + Namespace + "/compact"
	MethodHistory   = "_" + Namespace + "/history"
	MethodTurnEnded = "_" + Namespace + "/turn_ended"
)

// MethodSteering is the steering convention of other ACP agents and clients (Claude Code's ACP
// adapter, Nori, Martty): a message into the running turn. It commits a wake input as
// MethodSubmit does.
const MethodSteering = "_session/steering"

// ExtensionsVersion is the version of the Legion extensions this gateway speaks.
const ExtensionsVersion = 1

// ExtensionSet is what initialize states under agentCapabilities._meta[Namespace].
type ExtensionSet struct {
	Version int `json:"version"`
	// Prompt, NewSession and LoadSession name the Namespace/<field> keys those methods read.
	Prompt      []string `json:"prompt"`
	NewSession  []string `json:"newSession"`
	LoadSession []string `json:"loadSession"`
	// Update names the Namespace/<field> keys a session/update carries.
	Update        []string `json:"update"`
	Methods       []string `json:"methods"`
	Notifications []string `json:"notifications"`
}

// Extensions is the set this gateway states.
func Extensions() ExtensionSet {
	return ExtensionSet{
		Version:       ExtensionsVersion,
		Prompt:        []string{"deliveryId", "wake", "source"},
		NewSession:    []string{"agent", "tools"},
		LoadSession:   []string{"afterSeq"},
		Update:        []string{"seq", "delta", "attemptFailed", "turn", "step", "source", "deliveryId", "checkpoint"},
		Methods:       []string{MethodSubmit, MethodState, MethodCompact, MethodHistory, MethodSteering},
		Notifications: []string{MethodTurnEnded},
	}
}

// setMeta writes each field of v, a struct of JSON fields, to meta as the key Namespace/<field>.
func setMeta(meta *acp.Meta, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	for name, value := range fields {
		if *meta == nil {
			*meta = acp.Meta{}
		}
		(*meta)[Namespace+"/"+name] = value
	}
	return nil
}

// getMeta reads meta's Namespace/<field> keys into v, leaving the fields of keys meta lacks as
// they are.
func getMeta(meta acp.Meta, v any) error {
	fields := map[string]json.RawMessage{}
	for key, value := range meta {
		if name, ok := strings.CutPrefix(key, Namespace+"/"); ok {
			fields[name] = value
		}
	}
	if len(fields) == 0 {
		return nil
	}
	raw, err := json.Marshal(fields)
	if err == nil {
		err = json.Unmarshal(raw, v)
	}
	if err != nil {
		return acp.NewInvalidParams(map[string]string{"error": fmt.Sprintf("_meta %s/*: %v", Namespace, err)})
	}
	return nil
}

// PromptMeta is the Legion _meta of session/prompt. A prompt with no delivery id gets a new one,
// so only a client that names one can repeat a delivery safely. A prompt always wakes its
// session, so Wake may only be true; a quiet input goes through MethodSubmit. Source is acp,
// envoy or dispatch, acp by default.
type PromptMeta struct {
	DeliveryID string `json:"deliveryId,omitempty"`
	Wake       *bool  `json:"wake,omitempty"`
	Source     string `json:"source,omitempty"`
}

// NewSessionMeta is the Legion _meta of session/new: the agent definition to run, and the tools it
// may use, all of the definition's when empty.
type NewSessionMeta struct {
	Agent string   `json:"agent,omitempty"`
	Tools []string `json:"tools,omitempty"`
}

// LoadSessionMeta is the Legion _meta of session/load.
type LoadSessionMeta struct {
	AfterSeq *int64 `json:"afterSeq,omitempty"`
}

// LoadSessionResult is the Legion _meta of session/load's answer: the seq it replayed to, and
// whether it opened with the newest checkpoint.
type LoadSessionResult struct {
	HeadSeq        int64 `json:"headSeq"`
	FromCheckpoint bool  `json:"fromCheckpoint"`
}

// UpdateMeta is the Legion _meta of each session/update. Seq is the event the update shows (the
// checkpoint's for its window items); a token delta has none and says so. AttemptFailed marks the
// notice that a model's attempt stopped part way, after the text it streamed.
type UpdateMeta struct {
	Seq           int64  `json:"seq,omitempty"`
	Delta         bool   `json:"delta,omitempty"`
	AttemptFailed bool   `json:"attemptFailed,omitempty"`
	Turn          int    `json:"turn,omitempty"`
	Step          int    `json:"step,omitempty"`
	Source        string `json:"source,omitempty"`
	DeliveryID    string `json:"deliveryId,omitempty"`
	Checkpoint    bool   `json:"checkpoint,omitempty"`
}

// TurnEnded is the params of MethodTurnEnded, and the Legion _meta of session/prompt's answer,
// where InputSeq is the prompt's own input.
type TurnEnded struct {
	Session   string      `json:"sessionId"`
	Seq       int64       `json:"seq"`
	Turn      int         `json:"turn"`
	Code      string      `json:"code"`
	Model     string      `json:"model"`
	Usage     event.Usage `json:"usage"`
	InputSeqs []int64     `json:"inputSeqs"`
	InputSeq  int64       `json:"inputSeq,omitempty"`
}

func turnEndedNote(sid uuid.UUID, seq int64, end event.TurnEnded) TurnEnded {
	return TurnEnded{Session: sid.String(), Seq: seq, Turn: end.Turn, Code: string(end.Code), Model: end.Model, Usage: end.Usage, InputSeqs: end.InputSeqs}
}

// SubmitParams is MethodSubmit's request: an input committed without waiting for any turn.
type SubmitParams struct {
	SessionID  string             `json:"sessionId"`
	Prompt     []acp.ContentBlock `json:"prompt"`
	DeliveryID string             `json:"deliveryId,omitempty"`
	Wake       *bool              `json:"wake,omitempty"`
	Source     string             `json:"source,omitempty"`
}

// SubmitResult answers MethodSubmit once the input is committed: its seq, whether its delivery
// id was already in the log (then Seq is the first input's), and the turn that was running when
// it committed, 0 for none. A wake input that joined a running turn is listed in that turn's
// turn_ended; one that commits as the turn ends starts the next turn instead.
type SubmitResult struct {
	Seq        int64 `json:"seq"`
	Dup        bool  `json:"dup"`
	JoinedTurn int   `json:"joinedTurn"`
}

// SessionParams names a session: MethodState's request.
type SessionParams struct {
	SessionID string `json:"sessionId"`
}

// StateResult answers MethodState from the session's head row.
type StateResult struct {
	SessionID     string     `json:"sessionId"`
	State         string     `json:"state"`
	Agent         string     `json:"agent"`
	Parent        string     `json:"parent,omitempty"`
	Root          string     `json:"root"`
	Depth         int        `json:"depth"`
	HeadSeq       int64      `json:"headSeq"`
	CheckpointSeq int64      `json:"checkpointSeq"`
	OpenTurn      int        `json:"openTurn"`
	PendingInputs []int64    `json:"pendingInputs"`
	OpenCalls     []string   `json:"openCalls"`
	LeaseOwner    string     `json:"leaseOwner,omitempty"`
	LeaseEpoch    int64      `json:"leaseEpoch"`
	LeaseExpires  *time.Time `json:"leaseExpiresAt,omitempty"`
	CreatedAt     time.Time  `json:"createdAt"`
}

// CompactParams is MethodCompact's request. An empty Method asks for the agent definition's
// order of methods. A request with no delivery id gets one, so only a client that names one can
// repeat it safely.
type CompactParams struct {
	SessionID  string `json:"sessionId"`
	Method     string `json:"method,omitempty"`
	DeliveryID string `json:"deliveryId,omitempty"`
}

// CompactResult answers MethodCompact once the request is committed, with its seq and whether its
// delivery id was already in the log; the driver compacts when it reads it.
type CompactResult struct {
	Seq int64 `json:"seq"`
	Dup bool  `json:"dup"`
}

// HistoryParams is MethodHistory's request: the events with From <= seq <= To, at most
// HistoryPage of them.
type HistoryParams struct {
	SessionID string `json:"sessionId"`
	From      int64  `json:"from"`
	To        int64  `json:"to"`
}

// HistoryPage is the most events one MethodHistory answers.
const HistoryPage = 500

// HistoryResult answers MethodHistory. Next is the seq to ask from for the events after these,
// 0 when they reach To or the log's head.
type HistoryResult struct {
	Events []HistoryEvent `json:"events"`
	Next   int64          `json:"next"`
}

// HistoryEvent is one event as MethodHistory shows it: the envelope and the body, without the
// raw bytes, which can be a provider's whole output.
type HistoryEvent struct {
	Seq     int64           `json:"seq"`
	Kind    string          `json:"kind"`
	At      time.Time       `json:"at"`
	Author  string          `json:"author"`
	Epoch   int64           `json:"epoch"`
	Body    json.RawMessage `json:"body"`
	RawSize int             `json:"rawSize,omitempty"`
}

// SteeringParams is MethodSteering's request. Its _meta may hold steering.idleBehavior
// "promptRequired": with no turn running, nothing is committed and the client sends the prompt as
// a session/prompt instead. The Legion _meta keys of a prompt apply too.
type SteeringParams struct {
	SessionID string             `json:"sessionId"`
	Prompt    []acp.ContentBlock `json:"prompt"`
	Meta      acp.Meta           `json:"_meta,omitempty"`
}

// steeringMeta is the steering convention's own _meta.
type steeringMeta struct {
	IdleBehavior string `json:"idleBehavior,omitempty"`
}

// SteeringResult answers MethodSteering: injected when the input joined the running turn,
// startedNewTurn when no turn ran, promptRequired when no turn ran and the client asked to send
// the prompt itself (Reason noRunningTurn).
type SteeringResult struct {
	Outcome string `json:"outcome"`
	Reason  string `json:"reason,omitempty"`
}

// HandleExtensionMethod answers the Legion methods.
func (c *conn) HandleExtensionMethod(ctx context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
	case MethodSubmit:
		var p SubmitParams
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		return c.submit(ctx, p)
	case MethodState:
		var p SessionParams
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		return c.state(ctx, p)
	case MethodCompact:
		var p CompactParams
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		return c.compact(ctx, p)
	case MethodHistory:
		var p HistoryParams
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		return c.history(ctx, p)
	case MethodSteering:
		var p SteeringParams
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		return c.steer(ctx, p)
	}
	return nil, acp.NewMethodNotFound(method)
}

func decodeParams(params json.RawMessage, v any) error {
	if err := json.Unmarshal(params, v); err != nil {
		return acp.NewInvalidParams(map[string]string{"error": err.Error()})
	}
	return nil
}

func (c *conn) submit(ctx context.Context, p SubmitParams) (SubmitResult, error) {
	sid, err := sessionID(acp.SessionId(p.SessionID))
	if err != nil {
		return SubmitResult{}, err
	}
	in, err := promptInput(p.Prompt, p.DeliveryID, p.Wake, p.Source)
	if err != nil {
		return SubmitResult{}, err
	}
	c.own(in.DeliveryID)
	seq, dup, err := c.appendInput(ctx, sid, in)
	if err != nil {
		return SubmitResult{}, err
	}
	turn, err := c.turnAt(ctx, sid, seq)
	if err != nil {
		return SubmitResult{}, err
	}
	return SubmitResult{Seq: seq, Dup: dup, JoinedTurn: turn}, nil
}

// steer is MethodSteering as a submit of a wake input. With idleBehavior promptRequired it first
// reads whether a turn runs, and commits nothing when none does.
func (c *conn) steer(ctx context.Context, p SteeringParams) (SteeringResult, error) {
	var steering steeringMeta
	if raw, ok := p.Meta["steering"]; ok {
		if err := json.Unmarshal(raw, &steering); err != nil {
			return SteeringResult{}, acp.NewInvalidParams(map[string]string{"error": "_meta.steering: " + err.Error()})
		}
	}
	switch steering.IdleBehavior {
	case "", "promptRequired":
	default:
		return SteeringResult{}, acp.NewInvalidParams(map[string]string{"error": fmt.Sprintf("steering idleBehavior %q is not promptRequired", steering.IdleBehavior)})
	}
	var meta PromptMeta
	if err := getMeta(p.Meta, &meta); err != nil {
		return SteeringResult{}, err
	}
	if steering.IdleBehavior == "promptRequired" {
		sid, err := sessionID(acp.SessionId(p.SessionID))
		if err != nil {
			return SteeringResult{}, err
		}
		snap, err := c.g.log.Load(ctx, sid)
		if err != nil {
			return SteeringResult{}, logError(sid, err)
		}
		if snap.Head.OpenTurn == 0 {
			return SteeringResult{Outcome: "promptRequired", Reason: "noRunningTurn"}, nil
		}
	}
	wake := true
	res, err := c.submit(ctx, SubmitParams{SessionID: p.SessionID, Prompt: p.Prompt, DeliveryID: meta.DeliveryID, Wake: &wake, Source: meta.Source})
	if err != nil {
		return SteeringResult{}, err
	}
	if res.JoinedTurn != 0 {
		return SteeringResult{Outcome: "injected"}, nil
	}
	return SteeringResult{Outcome: "startedNewTurn"}, nil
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

func (c *conn) state(ctx context.Context, p SessionParams) (StateResult, error) {
	sid, err := sessionID(acp.SessionId(p.SessionID))
	if err != nil {
		return StateResult{}, err
	}
	snap, err := c.g.log.Load(ctx, sid)
	if err != nil {
		return StateResult{}, logError(sid, err)
	}
	h := snap.Head
	r := StateResult{
		SessionID:     sid.String(),
		State:         string(h.State),
		Agent:         h.Spec.Agent,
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
	return r, nil
}

func (c *conn) compact(ctx context.Context, p CompactParams) (CompactResult, error) {
	sid, err := sessionID(acp.SessionId(p.SessionID))
	if err != nil {
		return CompactResult{}, err
	}
	switch method := event.Method(p.Method); method {
	case "", event.MethodShake, event.MethodSoft, event.MethodRemote, event.MethodSnapcompact, event.MethodHandoff, event.MethodNewWindow:
	default:
		return CompactResult{}, acp.NewInvalidParams(map[string]string{"error": fmt.Sprintf("compaction method %q is none the harness knows", method)})
	}
	if p.DeliveryID == "" {
		p.DeliveryID = uuid.NewString()
	}
	ev, err := event.New(event.KindCompactRequested, event.AuthorGateway, event.CompactRequested{DeliveryID: p.DeliveryID, Method: event.Method(p.Method)})
	if err != nil {
		return CompactResult{}, err
	}
	seq, dup, err := c.g.log.AppendInput(ctx, sid, ev)
	if err != nil {
		return CompactResult{}, logError(sid, err)
	}
	return CompactResult{Seq: seq, Dup: dup}, nil
}

func (c *conn) history(ctx context.Context, p HistoryParams) (HistoryResult, error) {
	sid, err := sessionID(acp.SessionId(p.SessionID))
	if err != nil {
		return HistoryResult{}, err
	}
	if p.From < 1 || p.To < p.From {
		return HistoryResult{}, acp.NewInvalidParams(map[string]string{"error": fmt.Sprintf("from %d and to %d name no seqs: from is at least 1 and to at least from", p.From, p.To)})
	}
	to := min(p.To, p.From+HistoryPage-1)
	evs, err := c.g.log.Range(ctx, sid, p.From, to)
	if err != nil {
		return HistoryResult{}, logError(sid, err)
	}
	r := HistoryResult{Events: make([]HistoryEvent, 0, len(evs))}
	for _, ev := range evs {
		r.Events = append(r.Events, HistoryEvent{Seq: ev.Seq, Kind: string(ev.Kind), At: ev.At, Author: string(ev.Author), Epoch: ev.Epoch, Body: ev.Body, RawSize: len(ev.Raw)})
	}
	if to < p.To && len(evs) > 0 && evs[len(evs)-1].Seq == to {
		r.Next = to + 1
	}
	return r, nil
}
