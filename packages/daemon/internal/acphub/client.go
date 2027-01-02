package acphub

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"
)

const (
	takeTimeout = 30 * time.Second
	takeStep    = time.Second
	largestLine = 10 << 20
	liveBytes   = 64 << 10
	mostAnswers = 64
	largeLine   = 64 << 10
	partBytes   = 1 << 20
)

type client struct {
	hub    *Hub
	conn   net.Conn
	joined bool
	writes bool
	copies []string
	actor  string
	next   int64
	out    []answer
	open   int
	asking sync.WaitGroup
	calls  map[string]chan request
	called int64
	done   chan struct{}
}

type answer struct {
	after int64
	text  func() ([]byte, error)
}

type request struct {
	ID     json.RawMessage   `json:"id"`
	Method string            `json:"method"`
	Params json.RawMessage   `json:"params"`
	Result json.RawMessage   `json:"result"`
	Error  *acp.RequestError `json:"error"`
}

func (c *client) serve(ctx context.Context) {
	ctx, end := context.WithCancel(ctx)
	var reading sync.WaitGroup
	defer c.endCopies()
	defer reading.Wait()
	defer c.leave()
	defer end()
	defer func() { _ = c.conn.Close() }()
	defer context.AfterFunc(ctx, func() { _ = c.conn.Close() })()
	reading.Go(func() {
		defer c.asking.Wait()
		defer end()
		c.read(ctx)
	})
	if err := c.write(ctx); err != nil && ctx.Err() == nil {
		c.hub.log.Warn("a client of the agent is disconnected", "error", err)
	}
}

func (c *client) read(ctx context.Context) {
	lines := bufio.NewScanner(c.conn)
	lines.Buffer(nil, largestLine)
	for lines.Scan() {
		var asked request
		if err := json.Unmarshal(lines.Bytes(), &asked); err != nil {
			c.hub.log.Warn("a client of the agent sent a line that is no request, and is disconnected", "error", err)
			return
		}
		if asked.Method == "" && asked.ID != nil {
			c.answered(asked)
			continue
		}
		c.works(1)
		c.handle(ctx, asked)
		c.works(-1)
		most := mostAnswers
		if len(lines.Bytes()) > largeLine {
			most = 1
		}
		if !c.room(ctx, most) {
			return
		}
	}
	if errors.Is(lines.Err(), bufio.ErrTooLong) {
		c.hub.log.Warn("a client of the agent sent a line that is too long, and is disconnected", "most", largestLine)
	}
}

func (c *client) works(change int) {
	c.hub.mu.Lock()
	defer c.hub.mu.Unlock()
	c.open += change
	if change < 0 {
		c.hub.notify()
	}
}

func (c *client) room(ctx context.Context, most int) bool {
	for {
		c.hub.mu.Lock()
		free, changed := len(c.out) < most && len(c.out)+c.open < mostAnswers, c.hub.changed
		c.hub.mu.Unlock()
		if free {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-changed:
		}
	}
}

func (c *client) handle(ctx context.Context, asked request) {
	switch asked.Method {
	case acp.AgentMethodInitialize, legionacp.MethodAttach:
		switch {
		case !c.hub.opened(ctx):
			c.answer(asked, nil, acp.NewInternalError(map[string]string{"reason": legionacp.ErrSessionEnded}))
		case asked.Method == legionacp.MethodAttach:
			c.attach(asked)
		default:
			c.answer(asked, c.hub.hello(), nil)
		}
	case legionacp.MethodSessionHistory:
		c.history(asked)
	case acp.AgentMethodSessionCancel:
		c.cancel(asked)
	case legionacp.MethodSteering, acp.AgentMethodSessionPrompt, legionacp.MethodShell, legionacp.MethodRewind,
		acp.AgentMethodSessionSetConfigOption, acp.AgentMethodSessionSetMode:
		c.works(1)
		c.asking.Go(func() {
			defer c.works(-1)
			result, refusal := c.act(ctx, asked)
			if refusal != nil {
				result = nil
			}
			c.answer(asked, result, refusal)
		})
	case acp.AgentMethodSessionFork:
		c.works(1)
		c.asking.Go(func() {
			defer c.works(-1)
			if refusal := c.fork(ctx, asked); refusal != nil {
				c.answer(asked, nil, refusal)
			}
		})
	default:
		c.answer(asked, nil, acp.NewMethodNotFound(asked.Method))
	}
}

func (h *Hub) hello() acp.InitializeResponse {
	h.mu.Lock()
	defer h.mu.Unlock()
	return acp.InitializeResponse{
		ProtocolVersion: acp.ProtocolVersionNumber,
		AgentInfo:       h.program.AgentInfo,
		AgentCapabilities: acp.AgentCapabilities{
			PromptCapabilities:  h.program.AgentCapabilities.PromptCapabilities,
			SessionCapabilities: acp.SessionCapabilities{Fork: h.program.AgentCapabilities.SessionCapabilities.Fork},
			Meta: metaOf(legionacp.KeyExtensions, legionacp.ExtensionSet{
				Version:  legionacp.Version,
				Requests: []string{legionacp.KeyActingFor, legionacp.KeyAccess, legionacp.KeyHeadSeq},
				Update:   []string{legionacp.KeyLine, legionacp.KeyAt, legionacp.KeyTurn, legionacp.KeyActingFor, legionacp.KeyDeliveryID, legionacp.KeyFrom, legionacp.KeyDeliveryIDs},
				Methods:  []string{legionacp.MethodAttach, legionacp.MethodSessionHistory, legionacp.MethodSteering, legionacp.MethodShell, legionacp.MethodRewind},
				Prompt:   []string{legionacp.KeyDeliveryID, legionacp.KeyMessageKey, legionacp.KeyRole, legionacp.KeyHolderEpoch}, NewSession: []string{}, LoadSession: []string{}, Notifications: []string{},
			}),
		},
		Meta: metaOf(legionacp.SteeringKey, legionacp.SteeringSupported{Supported: true}),
	}
}

func (c *client) attach(asked request) {
	var params legionacp.AttachParams
	var access, actor string
	err := json.Unmarshal(asked.Params, &params)
	err = cmp.Or(err, text(params.Meta, legionacp.KeyAccess, &access), text(params.Meta, legionacp.KeyActingFor, &actor))
	if err == nil && actor == legionacp.ActorLegion {
		err = errors.New("no person is " + actor)
	}
	if err != nil {
		c.answer(asked, nil, invalid(err))
		return
	}
	h := c.hub
	h.mu.Lock()
	defer h.mu.Unlock()
	if params.SessionID != "" && params.SessionID != h.session {
		c.reply(asked, nil, noSession(params.SessionID))
		return
	}
	if c.joined {
		c.reply(asked, nil, acp.NewInvalidRequest(map[string]string{"error": "this connection has joined already"}))
		return
	}
	last := h.lines.last()
	c.joined, c.writes, c.actor, c.next = true, access == legionacp.AccessWrite, actor, last+1
	meta := metaOf(
		legionacp.KeyLog, h.name, legionacp.KeyLogStart, h.began.UnixMilli(),
		legionacp.KeyFirst, h.lines.first(), legionacp.KeyLast, last, legionacp.KeyState, h.standing(),
		legionacp.KeySources, h.sources,
	)
	if h.turn != "" {
		maps.Copy(meta, metaOf(legionacp.KeyTurn, h.turn))
	}
	c.reply(asked, legionacp.AttachResult{SessionID: h.session, HistoryPolicy: legionacp.HistoryPendingOnly, Meta: meta}, nil)
}

func (c *client) history(asked request) {
	var params legionacp.SessionHistoryParams
	if err := json.Unmarshal(asked.Params, &params); err != nil {
		c.answer(asked, nil, invalid(err))
		return
	}
	h := c.hub
	h.mu.Lock()
	defer h.mu.Unlock()
	first, last := h.lines.first(), h.lines.last()
	switch {
	case params.From < 1 || params.To < params.From || params.To > last:
		c.reply(asked, nil, invalid(fmt.Errorf("the lines %d to %d are not in 1 to %d", params.From, params.To, last)))
		return
	case params.To < first:
		c.reply(asked, nil, gone(first))
		return
	}
	from, part := h.lines.newest(params.From, params.To, partBytes)
	c.queue(answer{after: last, text: func() ([]byte, error) {
		data, err := part.read()
		if errors.Is(err, os.ErrClosed) {
			h.mu.Lock()
			defer h.mu.Unlock()
			return response(asked, nil, gone(h.lines.first()))
		}
		if err != nil {
			return nil, err
		}
		result := legionacp.SessionHistoryResult[json.RawMessage]{From: from, To: params.To, Updates: []json.RawMessage{}}
		for line := range bytes.Lines(data) {
			line = line[len(head) : len(line)-len(tail)]
			if about(line).Session == params.SessionID {
				result.Updates = append(result.Updates, line)
			}
		}
		return response(asked, result, nil)
	}})
}

func gone(first int64) *acp.RequestError {
	return acp.NewInvalidParams(map[string]any{"error": "these lines are gone", legionacp.KeyFirst: first})
}

func (c *client) cancel(asked request) {
	var params acp.CancelNotification
	var turn string
	if err := json.Unmarshal(asked.Params, &params); err != nil {
		c.hub.log.Warn("a client's stop cannot be read", "error", err)
		return
	}
	if err := text(params.Meta, legionacp.KeyTurn, &turn); err != nil {
		c.hub.log.Warn("a client's stop names no turn that can be read", "error", err)
		return
	}
	h := c.hub
	if copied := string(params.SessionId); c.owns(copied) {
		h.agent.StopCopy(copied)
		return
	}
	h.mu.Lock()
	may, turn := c.writes && string(params.SessionId) == h.session, cmp.Or(turn, h.turn)
	h.mu.Unlock()
	if may && turn != "" {
		h.agent.Stop(turn)
	}
}

func (c *client) act(ctx context.Context, asked request) (any, *acp.RequestError) {
	switch asked.Method {
	case legionacp.MethodShell:
		return c.shell(ctx, asked)
	case legionacp.MethodRewind:
		return c.rewind(ctx, asked)
	case acp.AgentMethodSessionSetConfigOption:
		return c.setOption(ctx, asked)
	case acp.AgentMethodSessionSetMode:
		return c.setMode(ctx, asked)
	default:
		return c.message(ctx, asked)
	}
}

func (c *client) message(ctx context.Context, asked request) (any, *acp.RequestError) {
	var params legionacp.SteeringParams
	if err := json.Unmarshal(asked.Params, &params); err != nil {
		return nil, invalid(err)
	}
	if len(params.Prompt) == 0 {
		return nil, invalid(errors.New("a message has a prompt"))
	}
	if asked.Method == acp.AgentMethodSessionPrompt && c.owns(params.SessionID) {
		return c.hub.agent.PromptCopy(ctx, params.SessionID, params.Prompt)
	}
	id, actor, refusal := c.delivery(params.SessionID, params.Meta)
	if refusal != nil {
		return nil, refusal
	}
	message := Message{ID: id, Actor: actor, Blocks: params.Prompt}
	if err := text(params.Meta, legionacp.KeyMessageKey, &message.Key); err != nil {
		return nil, invalid(err)
	}
	if err := c.role(params.Meta, &message); err != nil {
		return nil, invalid(err)
	}
	if asked.Method == legionacp.MethodSteering {
		return c.hub.agent.Steer(ctx, message)
	}
	reason, refusal := c.hub.agent.Prompt(ctx, message)
	return acp.PromptResponse{StopReason: reason}, refusal
}

func (c *client) shell(ctx context.Context, asked request) (any, *acp.RequestError) {
	var params legionacp.ShellParams
	if err := json.Unmarshal(asked.Params, &params); err != nil {
		return nil, invalid(err)
	}
	if strings.TrimSpace(params.Command) == "" {
		return nil, invalid(errors.New("the command is empty"))
	}
	id, actor, refusal := c.delivery(params.SessionID, params.Meta)
	if refusal != nil {
		return nil, refusal
	}
	if !strings.HasPrefix(actor, "person:") {
		return nil, invalid(errors.New("only a person runs a command"))
	}
	return c.hub.agent.Shell(ctx, Command{ID: id, Actor: actor, Line: params.Command})
}

func (c *client) setOption(ctx context.Context, asked request) (any, *acp.RequestError) {
	var params acp.SetSessionConfigOptionRequest
	if err := json.Unmarshal(asked.Params, &params); err != nil {
		return nil, invalid(err)
	}
	var session acp.SessionId
	var meta acp.Meta
	switch {
	case params.ValueId != nil:
		session, meta, params.ValueId.Meta = params.ValueId.SessionId, params.ValueId.Meta, nil
	case params.Boolean != nil:
		session, meta, params.Boolean.Meta = params.Boolean.SessionId, params.Boolean.Meta, nil
	}
	if _, refusal := c.may(string(session), meta); refusal != nil {
		return nil, refusal
	}
	options, refusal := c.hub.agent.SetOption(ctx, params)
	return acp.SetSessionConfigOptionResponse{ConfigOptions: options}, refusal
}

func (c *client) setMode(ctx context.Context, asked request) (any, *acp.RequestError) {
	var params acp.SetSessionModeRequest
	if err := json.Unmarshal(asked.Params, &params); err != nil {
		return nil, invalid(err)
	}
	if _, refusal := c.may(string(params.SessionId), params.Meta); refusal != nil {
		return nil, refusal
	}
	return acp.SetSessionModeResponse{}, c.hub.agent.SetMode(ctx, params.ModeId)
}

func (c *client) delivery(session string, meta acp.Meta) (id, actor string, refusal *acp.RequestError) {
	if err := text(meta, legionacp.KeyDeliveryID, &id); err != nil {
		return "", "", invalid(err)
	}
	if id == "" {
		return "", "", invalid(errors.New(legionacp.KeyDeliveryID + " is missing"))
	}
	actor, refusal = c.may(session, meta)
	return id, actor, refusal
}

func (c *client) may(session string, meta acp.Meta) (actor string, refusal *acp.RequestError) {
	if err := text(meta, legionacp.KeyActingFor, &actor); err != nil {
		return "", invalid(err)
	}
	h := c.hub
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case session != h.session:
		return "", noSession(session)
	case !c.writes:
		return "", acp.NewRequestError(legionacp.CodeNotAuthorized, "Not authorized", map[string]string{"reason": legionacp.ReasonWatchOnly, "error": "this connection only watches"})
	case c.actor != "" && cmp.Or(actor, c.actor) != c.actor:
		return "", invalid(errors.New("this connection is for " + c.actor))
	}
	return cmp.Or(actor, c.actor), nil
}

func text(meta acp.Meta, key string, value *string) error {
	held, found := meta[key]
	if !found {
		return nil
	}
	if err := json.Unmarshal(held, value); err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	return nil
}

func (c *client) answer(asked request, result any, refusal *acp.RequestError) {
	c.hub.mu.Lock()
	defer c.hub.mu.Unlock()
	c.reply(asked, result, refusal)
}

func (c *client) reply(asked request, result any, refusal *acp.RequestError) {
	if asked.ID == nil {
		return
	}
	c.queue(answer{after: c.hub.lines.last(), text: func() ([]byte, error) { return response(asked, result, refusal) }})
}

func (c *client) queue(next answer) {
	c.out = append(c.out, next)
	c.hub.notify()
}

func response(asked request, result any, refusal *acp.RequestError) ([]byte, error) {
	reply := struct {
		Version string            `json:"jsonrpc"`
		ID      json.RawMessage   `json:"id"`
		Result  any               `json:"result,omitempty"`
		Error   *acp.RequestError `json:"error,omitempty"`
	}{"2.0", asked.ID, result, refusal}
	data, err := encode(reply)
	return append(data, '\n'), err
}

func invalid(err error) *acp.RequestError {
	return acp.NewInvalidParams(map[string]string{"error": err.Error()})
}

func noSession(session string) *acp.RequestError {
	return acp.NewRequestError(legionacp.CodeSessionNotFound, "Session not found", map[string]string{"sessionId": session})
}

// AdmissionClosed is the refusal of a message while turn admission is closed: Legion's daemon prepares a
// suspend of the agent's actor. Nothing of the message is saved and no line comes for it, so the client
// keeps the message, does not confirm it, and sends it again later with the same delivery ID.
func AdmissionClosed() *acp.RequestError {
	return acp.NewRequestError(legionacp.CodeAdmissionClosed, "Admission closed", map[string]string{"reason": legionacp.ReasonAdmissionClosed})
}

func (c *client) write(ctx context.Context) error {
	for {
		text, err := c.wait(ctx)
		if text == nil {
			return err
		}
		data, err := text()
		if err != nil {
			return err
		}
		if err := c.send(data); err != nil {
			return err
		}
	}
}

func (c *client) wait(ctx context.Context) (func() ([]byte, error), error) {
	h := c.hub
	for {
		h.mu.Lock()
		last, changed, over := h.lines.last(), h.changed, h.closed && c.open == 0
		behind := c.joined && c.next <= last
		if len(c.out) > 0 && (!behind || c.out[0].after < c.next) {
			next := c.out[0]
			c.out = slices.Delete(c.out, 0, 1)
			h.notify()
			h.mu.Unlock()
			return next.text, nil
		}
		if behind && c.next < h.lines.first() {
			h.mu.Unlock()
			return nil, tooSlow(c.next)
		}
		if behind {
			next := c.next
			line, part := h.lines.oldest(next, last, liveBytes)
			c.next = line + 1
			h.mu.Unlock()
			return func() ([]byte, error) {
				data, err := part.read()
				if errors.Is(err, os.ErrClosed) {
					return nil, tooSlow(next)
				}
				return data, err
			}, nil
		}
		h.mu.Unlock()
		if over {
			return nil, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-changed:
		}
	}
}

func tooSlow(next int64) error {
	return fmt.Errorf("it is so slow that its next line %d is gone", next)
}

func (c *client) send(data []byte) error {
	for idle := time.Duration(0); len(data) > 0; {
		if err := c.conn.SetWriteDeadline(time.Now().Add(takeStep)); err != nil {
			return err
		}
		written, err := c.conn.Write(data)
		if err != nil && !errors.Is(err, os.ErrDeadlineExceeded) {
			return err
		}
		if data = data[written:]; written > 0 {
			idle = 0
		} else if idle += takeStep; idle >= takeTimeout {
			return fmt.Errorf("it took nothing for %v: %w", idle, err)
		}
	}
	return nil
}
