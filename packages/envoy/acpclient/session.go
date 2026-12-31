package acpclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"
)

// ReopenRequest is what Resume and Load need beside the session's ID.
// An agent does not keep the system prompt of session/new, so a caller that wants it gives it again.
type ReopenRequest struct {
	// Cwd is the session's working directory. An agent that holds the session open keeps the
	// directory it was opened with: Codex answers a resume with another Cwd without an error and
	// changes nothing, and takes the new one only after Close (codex-acp 2.18.0, measured by
	// INFRA-8609's Codex lead on 2026-12-27).
	Cwd string
	// McpServers are the servers to connect for the session, and nil is none. The SDK writes an
	// empty list where session/load states one and nothing where session/resume does not, so this
	// package passes the caller's list on unchanged.
	McpServers   []acp.McpServer
	SystemPrompt *acp.SystemPrompt
	// Meta goes in the request's _meta.
	Meta map[string]any
}

// Session is one conversation with the agent.
type Session struct {
	c       *Conn
	id      acp.SessionId
	meta    map[string]any
	options []acp.SessionConfigOption
}

// ID is the session's ID, as the agent gave it.
func (s *Session) ID() acp.SessionId { return s.id }

// Meta is the _meta of the answer that opened the session, unchanged. A number in it keeps every
// digit, as a json.Number.
func (s *Session) Meta() map[string]any { return s.meta }

// Session is the session id that this connection has joined with Attach.
func (c *Conn) Session(id acp.SessionId) *Session { return &Session{c: c, id: id} }

// ConfigOptions are the settings in the answer that opened the session, with the value of each at that
// time. A later change comes only as an update.
func (s *Session) ConfigOptions() []acp.SessionConfigOption { return s.options }

// New opens a new session. Nothing else in this package does.
func (c *Conn) New(ctx context.Context, r acp.NewSessionRequest) (*Session, error) {
	resp, err := request(ctx, c, func(ctx context.Context) (acp.NewSessionResponse, error) { return c.csc.NewSession(ctx, r) })
	if err != nil {
		return nil, err
	}
	return &Session{c: c, id: resp.SessionId, meta: metaMap(resp.Meta), options: resp.ConfigOptions}, nil
}

// Resume sends session/resume and nothing else. It fails with ErrNotOffered where the agent does
// not offer it, and with ErrNoSession where the agent does not hold id. A failure is an error: it
// never becomes Load and never becomes a new session.
//
// Where the agent opened the session and only the wait for its updates ended, the session comes
// back beside that error. The agent holds it open either way, so a caller that threw it away
// would have to ask again, and an agent that holds one session at a time refuses that.
func (c *Conn) Resume(ctx context.Context, id acp.SessionId, r ReopenRequest) (*Session, error) {
	if c.agent.AgentCapabilities.SessionCapabilities.Resume == nil {
		return nil, ErrNotOffered
	}
	meta, err := metaOf(r.Meta)
	if err != nil {
		return nil, err
	}
	resp, err := request(ctx, c, func(ctx context.Context) (acp.ResumeSessionResponse, error) {
		return c.csc.ResumeSession(ctx, acp.ResumeSessionRequest{
			SessionId:    id,
			Cwd:          r.Cwd,
			McpServers:   r.McpServers,
			SystemPrompt: r.SystemPrompt,
			Meta:         meta,
		})
	})
	if err != nil {
		return nil, reopenError(err)
	}
	return &Session{c: c, id: id, meta: metaMap(resp.Meta), options: resp.ConfigOptions}, c.settle(ctx)
}

// Load sends session/load and nothing else, also where the agent offers session/resume. A caller
// that needs the stored updates again uses it. It fails as Resume does, and keeps the session the
// same way.
func (c *Conn) Load(ctx context.Context, id acp.SessionId, r ReopenRequest) (*Session, error) {
	if !c.agent.AgentCapabilities.LoadSession {
		return nil, ErrNotOffered
	}
	meta, err := metaOf(r.Meta)
	if err != nil {
		return nil, err
	}
	resp, err := request(ctx, c, func(ctx context.Context) (acp.LoadSessionResponse, error) {
		return c.csc.LoadSession(ctx, acp.LoadSessionRequest{
			SessionId:    id,
			Cwd:          r.Cwd,
			McpServers:   r.McpServers,
			SystemPrompt: r.SystemPrompt,
			Meta:         meta,
		})
	})
	if err != nil {
		return nil, reopenError(err)
	}
	return &Session{c: c, id: id, meta: metaMap(resp.Meta), options: resp.ConfigOptions}, c.settle(ctx)
}

// Prompt starts a turn and returns when that turn ends, well or with an error, after the handler
// had each update that came before the answer. It fails with ErrBusy where the agent says that a
// turn runs.
//
// A ctx that ends during the turn stops the wait and not the turn: the request runs on the
// connection's own context, so no $/cancel_request follows the caller's ctx to the agent. Cancel
// stops the turn. A ctx that had ended before the call starts no turn: that is ErrNotSent.
//
// The answer is the agent's whenever the turn ended, also beside an error: a ctx that ends during
// the wait for the handler gives the agent's acp.PromptResponse and a non-nil error, where a
// failed turn gives the zero value. This package reads nothing out of that answer, so a caller
// that tells the two apart by its StopReason is trusting the agent to have sent one.
func (s *Session) Prompt(ctx context.Context, r acp.PromptRequest) (acp.PromptResponse, error) {
	if ctx.Err() != nil {
		return acp.PromptResponse{}, stopped(ctx, ErrNotSent)
	}
	r.SessionId = s.id

	// The request runs on a ctx that never ends, because the SDK sends session/cancel when it does.
	// The end of the connection ends the wait without it.
	replied := make(chan reply[acp.PromptResponse], 1)
	go func() {
		resp, err := s.c.csc.Prompt(context.WithoutCancel(ctx), r)
		replied <- reply[acp.PromptResponse]{resp, err}
	}()
	a, ok := first(ctx, replied)
	if !ok {
		return acp.PromptResponse{}, stopped(ctx, nil)
	}
	err := s.c.answer(context.WithoutCancel(ctx), a.err)
	switch {
	case hasReason(err, reasonBusy):
		err = named(ErrBusy, err)
	case neverTaken(err):
		err = named(ErrNeverTaken, err)
	}
	// A failed turn sent updates too, so the wait comes before either answer.
	return a.value, errors.Join(err, s.c.settle(ctx))
}

func neverTaken(err error) bool {
	return hasReason(err, reasonTakenBack) || hasReason(err, reasonPlanMode)
}

// Fork copies the session, so that a question to the copy leaves no trace in it. It fails with
// ErrNotOffered where the agent does not offer it.
func (s *Session) Fork(ctx context.Context, cwd string) (*Session, error) {
	if s.c.agent.AgentCapabilities.SessionCapabilities.Fork == nil {
		return nil, ErrNotOffered
	}
	resp, err := request(ctx, s.c, func(ctx context.Context) (acp.UnstableForkSessionResponse, error) {
		return s.c.csc.UnstableForkSession(ctx, acp.UnstableForkSessionRequest{SessionId: s.id, Cwd: cwd})
	})
	if err != nil {
		return nil, err
	}
	return &Session{c: s.c, id: resp.SessionId, meta: metaMap(resp.Meta), options: resp.ConfigOptions}, nil
}

// Close sends session/close: the agent frees what it holds for the session, and the stored
// conversation stays, so Resume can open it again, also with another Cwd. It fails with
// ErrNotOffered where the agent does not offer it.
func (s *Session) Close(ctx context.Context) error {
	if s.c.agent.AgentCapabilities.SessionCapabilities.Close == nil {
		return ErrNotOffered
	}
	_, err := request(ctx, s.c, func(ctx context.Context) (acp.CloseSessionResponse, error) {
		return s.c.csc.CloseSession(ctx, acp.CloseSessionRequest{SessionId: s.id})
	})
	if err != nil {
		return reopenError(err)
	}
	return s.c.settle(ctx)
}

// Steer puts a message into the running turn through _session/steering. It fails with ErrIdle
// where no turn runs, with ErrHeld where the message may not start one either, and with ErrNoSteering
// where the agent does not offer it. A Steer that answers ErrIdle put nothing into the conversation, so
// the caller can send the same blocks with Prompt: this package always asks for that behaviour, and meta
// cannot change it. The handler had each update that came before that answer or before ErrHeld, so the
// caller knows what they say of the message.
//
// Only an answer that says the agent took the message is a success. An answer this package does
// not know is an error too, because a caller that read it as a success would lose the message.
// Where the caller's ctx or the connection ended first, the agent may have taken the message.
// A ctx that ends takes nothing back: no $/cancel_request follows it, as for Prompt.
func (s *Session) Steer(ctx context.Context, blocks []acp.ContentBlock, meta map[string]any) error {
	if !s.c.steering {
		return ErrNoSteering
	}
	m, err := metaOf(meta)
	if err != nil {
		return err
	}
	if m == nil {
		m = acp.Meta{}
	}
	if err := m.Set(legionacp.SteeringKey, legionacp.SteeringMeta{IdleBehavior: legionacp.IdlePromptRequired}); err != nil {
		return err
	}

	if ctx.Err() != nil {
		return stopped(ctx, ErrNotSent)
	}
	// As for Prompt: a request that ends with the caller's ctx sends $/cancel_request.
	replied := make(chan reply[json.RawMessage], 1)
	go func() {
		raw, err := s.c.Call(context.WithoutCancel(ctx), legionacp.MethodSteering, legionacp.SteeringParams{
			SessionID: string(s.id),
			Prompt:    blocks,
			Meta:      m,
		})
		replied <- reply[json.RawMessage]{raw, err}
	}()
	a, ok := first(ctx, replied)
	if !ok {
		return stopped(ctx, nil)
	}
	raw, err := a.value, a.err
	if err != nil {
		if isMethodNotFound(err) {
			return named(ErrNoSteering, err)
		}
		if neverTaken(err) {
			return named(ErrNeverTaken, err)
		}
		return err
	}

	var result legionacp.SteeringResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return fmt.Errorf("acpclient: the agent's steering answer: %w", err)
	}
	switch result.Outcome {
	case legionacp.OutcomeInjected:
		return nil
	case outcomeFailed:
		return ErrSteerRefused
	case legionacp.OutcomeStartedNewTurn:
		return ErrSteerStartedTurn
	case legionacp.OutcomePromptRequired:
		if result.Reason != "" && result.Reason != legionacp.ReasonNoRunningTurn {
			return errors.Join(ErrHeld, s.c.settle(ctx))
		}
		return errors.Join(ErrIdle, s.c.settle(ctx))
	default:
		return fmt.Errorf("%w: %q", ErrSteerUnknown, result.Outcome)
	}
}

// Cancel stops the running turn and keeps the session.
func (s *Session) Cancel(ctx context.Context) error {
	return s.c.tell(ctx, func(ctx context.Context) error {
		return s.c.csc.Cancel(ctx, acp.CancelNotification{SessionId: s.id})
	})
}

// Fork makes a copy of the conversation with session/fork, and gives the copy's session beside the
// agent's answer. The caller names all but the session. Lines of the copy can reach the handler before
// Fork returns. It fails with ErrNotOffered where the agent does not offer it.
func (s *Session) Fork(ctx context.Context, r acp.UnstableForkSessionRequest) (*Session, acp.UnstableForkSessionResponse, error) {
	if s.c.agent.AgentCapabilities.SessionCapabilities.Fork == nil {
		return nil, acp.UnstableForkSessionResponse{}, ErrNotOffered
	}
	r.SessionId = s.id
	resp, err := request(ctx, s.c, func(ctx context.Context) (acp.UnstableForkSessionResponse, error) {
		return s.c.csc.UnstableForkSession(ctx, r)
	})
	if err != nil {
		return nil, resp, reopenError(err)
	}
	return &Session{c: s.c, id: resp.SessionId, meta: metaMap(resp.Meta), options: resp.ConfigOptions}, resp, s.c.settle(ctx)
}

// Delete sends session/delete: the agent ends a turn of the session, and lists it no more. It fails with
// ErrNotOffered where the agent does not offer it.
func (s *Session) Delete(ctx context.Context) error {
	if s.c.agent.AgentCapabilities.SessionCapabilities.Delete == nil {
		return ErrNotOffered
	}
	_, err := request(ctx, s.c, func(ctx context.Context) (acp.DeleteSessionResponse, error) {
		return s.c.csc.DeleteSession(ctx, acp.DeleteSessionRequest{SessionId: s.id})
	})
	return reopenError(err)
}

// Rewind takes everything from this cursor on out of the conversation with _session/rewind, and gives the
// agent's answer. The agent named the cursor in a cursor_update (Options.Cursors).
func (s *Session) Rewind(ctx context.Context, cursor string) (legionacp.RewindResult, error) {
	var result legionacp.RewindResult
	raw, err := s.c.Call(ctx, legionacp.MethodRewind, legionacp.RewindParams{SessionID: string(s.id), Cursor: cursor})
	if err == nil {
		err = json.Unmarshal(raw, &result)
	}
	if err != nil {
		return result, err
	}
	return result, s.c.settle(ctx)
}

// SetOption sets one of the session's configuration options, such as its model.
func (s *Session) SetOption(ctx context.Context, id acp.SessionConfigId, value string) error {
	_, err := s.Configure(ctx, acp.SetSessionConfigOptionRequest{
		ValueId: &acp.SetSessionConfigOptionValueId{SessionId: s.id, ConfigId: id, Value: acp.SessionConfigValueId(value)},
	})
	return err
}

// Configure sends session/set_config_option as the caller has it, and returns all the settings from the
// answer. The handler has had each update that came before the answer: an agent can say a change in both,
// and Claude Code says some in the answer only.
func (s *Session) Configure(ctx context.Context, r acp.SetSessionConfigOptionRequest) ([]acp.SessionConfigOption, error) {
	resp, err := request(ctx, s.c, func(ctx context.Context) (acp.SetSessionConfigOptionResponse, error) {
		return s.c.csc.SetSessionConfigOption(ctx, r)
	})
	if err != nil {
		return nil, err
	}
	return resp.ConfigOptions, s.c.settle(ctx)
}

// SetMode sets the session's mode with session/set_mode.
func (s *Session) SetMode(ctx context.Context, mode acp.SessionModeId) error {
	_, err := request(ctx, s.c, func(ctx context.Context) (acp.SetSessionModeResponse, error) {
		return s.c.csc.SetSessionMode(ctx, acp.SetSessionModeRequest{SessionId: s.id, ModeId: mode})
	})
	if err != nil {
		return err
	}
	return s.c.settle(ctx)
}

// reopenError names what a failed session/resume, session/load or session/close means, where the
// agent said so: a method it does not serve, and a session it does not hold, mean the same for
// all three. Anything else stays as the agent answered it.
func reopenError(err error) error {
	switch {
	case isMethodNotFound(err):
		return named(ErrNotOffered, err)
	case hasReason(err, reasonUnknownSession):
		return named(ErrNoSession, err)
	default:
		if re, ok := requestError(err); ok && re.Code == codeResourceNotFound {
			return named(ErrNoSession, err)
		}
		return err
	}
}

// metaOf encodes a caller's _meta, and is nil for none.
func metaOf(values map[string]any) (acp.Meta, error) {
	if len(values) == 0 {
		return nil, nil
	}
	meta, err := acp.NewMeta(values)
	if err != nil {
		return nil, fmt.Errorf("acpclient: encoding _meta: %w", err)
	}
	return meta, nil
}

// metaMap is an agent's _meta as the caller reads it. A number keeps every digit as a
// json.Number, and a value this package cannot decode stays as the agent's own bytes.
func metaMap(meta acp.Meta) map[string]any {
	if len(meta) == 0 {
		return nil
	}
	out := make(map[string]any, len(meta))
	for key, raw := range meta {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		var value any
		if err := decoder.Decode(&value); err != nil {
			out[key] = json.RawMessage(bytes.Clone(raw))
			continue
		}
		out[key] = value
	}
	return out
}
