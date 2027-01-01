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
	next   int64
	out    []answer
	open   int
}

type answer struct {
	after int64
	text  func() ([]byte, error)
}

type request struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

func (c *client) serve(ctx context.Context) {
	ctx, end := context.WithCancel(ctx)
	var reading sync.WaitGroup
	defer reading.Wait()
	defer end()
	defer func() { _ = c.conn.Close() }()
	defer context.AfterFunc(ctx, func() { _ = c.conn.Close() })()
	reading.Go(func() {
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
	if c.hub.closed {
		c.hub.notify()
	}
}

func (c *client) room(ctx context.Context, most int) bool {
	for {
		c.hub.mu.Lock()
		waiting, changed := len(c.out), c.hub.changed
		c.hub.mu.Unlock()
		if waiting < most {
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
			PromptCapabilities: h.program.AgentCapabilities.PromptCapabilities,
			Meta: metaOf(legionacp.KeyExtensions, legionacp.ExtensionSet{
				Version:  legionacp.Version,
				Requests: []string{legionacp.KeyAccess},
				Update:   []string{legionacp.KeyLine, legionacp.KeyAt, legionacp.KeyTurn},
				Methods:  []string{legionacp.MethodAttach, legionacp.MethodSessionHistory},
				Prompt:   []string{}, NewSession: []string{}, LoadSession: []string{}, Notifications: []string{},
			}),
		},
	}
}

func (c *client) attach(asked request) {
	var params legionacp.AttachParams
	var access string
	if err := json.Unmarshal(asked.Params, &params); err != nil {
		c.answer(asked, nil, invalid(err))
		return
	}
	if held, found := params.Meta[legionacp.KeyAccess]; found {
		if err := json.Unmarshal(held, &access); err != nil {
			c.answer(asked, nil, invalid(fmt.Errorf("%s: %w", legionacp.KeyAccess, err)))
			return
		}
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
	c.joined, c.writes, c.next = true, access == legionacp.AccessWrite, last+1
	meta := metaOf(
		legionacp.KeyLog, h.name, legionacp.KeyLogStart, h.began.UnixMilli(),
		legionacp.KeyFirst, h.lines.first(), legionacp.KeyLast, last, legionacp.KeyState, h.standing(),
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
	if held, found := params.Meta[legionacp.KeyTurn]; found {
		if err := json.Unmarshal(held, &turn); err != nil {
			c.hub.log.Warn("a client's stop names no turn that can be read", "error", err)
			return
		}
	}
	h := c.hub
	h.mu.Lock()
	may, turn := c.writes && string(params.SessionId) == h.session, cmp.Or(turn, h.turn)
	h.mu.Unlock()
	if may && turn != "" {
		h.agent.Stop(turn)
	}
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
