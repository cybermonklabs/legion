package omp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sjawhar/envoy/agenthost/abi/engine"
)

var defaultHello = json.RawMessage(`{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"agent-host","version":"0"}}`)

type toolConn struct {
	server *server
	conn   mcp.Connection
	cancel context.CancelFunc

	mu       sync.Mutex
	waiting  map[string]chan *jsonrpc.Response
	inflight map[string]jsonrpc.ID
	closed   bool
}

func (s *server) dial(ctx context.Context, socketPath string) (*toolConn, error) {
	tools, err := s.options.Tools(socketPath)
	if err != nil {
		return nil, fmt.Errorf("start the tools: %w", err)
	}
	ctx, cancel := context.WithCancel(ctx)
	clientSide, serverSide := mcp.NewInMemoryTransports()
	if _, err := tools.Connect(ctx, serverSide, nil); err != nil {
		cancel()
		return nil, fmt.Errorf("connect the tools: %w", err)
	}
	conn, err := clientSide.Connect(ctx)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("connect to the tools: %w", err)
	}
	c := &toolConn{server: s, conn: conn, cancel: cancel, waiting: map[string]chan *jsonrpc.Response{}, inflight: map[string]jsonrpc.ID{}}
	s.spawn(c.pump)
	return c, nil
}

func (c *toolConn) pump() {
	for {
		msg, err := c.conn.Read(context.Background())
		if err != nil {
			c.stopped()
			return
		}
		switch m := msg.(type) {
		case *jsonrpc.Response:
			key := idKey(m.ID)
			c.mu.Lock()
			if waiter := c.waiting[key]; waiter != nil {
				delete(c.waiting, key)
				c.mu.Unlock()
				waiter <- m
				continue
			}
			delete(c.inflight, key)
			c.mu.Unlock()
			c.server.forget(key, c)
			if err := c.server.out.write(m); err != nil {
				c.server.log.Warn("the pipe did not take a tool answer", "error", err)
			}
		case *jsonrpc.Request:
			if m.ID.IsValid() {
				_ = c.conn.Write(context.Background(), &jsonrpc.Response{ID: m.ID, Error: &jsonrpc.Error{
					Code: jsonrpc.CodeMethodNotFound, Message: "the Oh My Pi pipe answers no request of the tools",
				}})
				continue
			}
			if err := c.server.out.write(m); err != nil {
				c.server.log.Warn("the pipe did not take a tool notification", "error", err)
			}
		}
	}
}

func (c *toolConn) stopped() {
	c.mu.Lock()
	c.closed = true
	inflight := c.inflight
	c.inflight = map[string]jsonrpc.ID{}
	waiting := c.waiting
	c.waiting = map[string]chan *jsonrpc.Response{}
	c.mu.Unlock()
	for key, id := range inflight {
		c.server.forget(key, c)
		c.server.fail(id, jsonrpc.CodeInternalError, "the session's tools stopped before the call ended")
	}
	for _, waiter := range waiting {
		close(waiter)
	}
}

func (c *toolConn) close() {
	c.cancel()
	_ = c.conn.Close()
}

func (c *toolConn) handshake(ctx context.Context, hello json.RawMessage) error {
	id, err := jsonrpc.MakeID(internalInit)
	if err != nil {
		return err
	}
	waiter := make(chan *jsonrpc.Response, 1)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return errClosed
	}
	c.waiting[idKey(id)] = waiter
	c.mu.Unlock()
	if err := c.conn.Write(ctx, &jsonrpc.Request{ID: id, Method: "initialize", Params: hello}); err != nil {
		return fmt.Errorf("initialize the tools: %w", err)
	}
	select {
	case answer, ok := <-waiter:
		if !ok {
			return errClosed
		}
		if answer.Error != nil {
			return fmt.Errorf("initialize the tools: %w", answer.Error)
		}
	case <-ctx.Done():
		return ctx.Err()
	}
	return c.conn.Write(ctx, &jsonrpc.Request{Method: "notifications/initialized", Params: json.RawMessage(`{}`)})
}

func (c *toolConn) forward(req *jsonrpc.Request) {
	if req.ID.IsValid() {
		key := idKey(req.ID)
		c.mu.Lock()
		if c.closed {
			c.mu.Unlock()
			c.server.fail(req.ID, jsonrpc.CodeInvalidParams, errClosed.Error())
			return
		}
		c.inflight[key] = req.ID
		c.mu.Unlock()
		c.server.mu.Lock()
		c.server.calls[key] = c
		c.server.mu.Unlock()
	}
	if err := c.conn.Write(c.server.ctx, req); err != nil && req.ID.IsValid() {
		key := idKey(req.ID)
		c.mu.Lock()
		_, pending := c.inflight[key]
		delete(c.inflight, key)
		c.mu.Unlock()
		c.server.forget(key, c)
		if pending {
			c.server.fail(req.ID, jsonrpc.CodeInternalError, fmt.Sprintf("the tools did not take the request: %v", err))
		}
	}
}

func (s *server) forget(key string, c *toolConn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.calls[key] == c {
		delete(s.calls, key)
	}
}

func (s *server) toCatalogue(req *jsonrpc.Request) {
	s.mu.Lock()
	if req.Method == "initialize" {
		s.hello = req.Params
	}
	c := s.catalogue
	s.mu.Unlock()
	if c == nil {
		var err error
		c, err = s.dial(s.ctx, "")
		if err != nil {
			if req.ID.IsValid() {
				s.fail(req.ID, jsonrpc.CodeInternalError, err.Error())
			}
			return
		}
		s.mu.Lock()
		s.catalogue = c
		s.mu.Unlock()
	}
	c.forward(req)
}

func (s *server) callTool(req *jsonrpc.Request) {
	var p struct {
		Meta map[string]json.RawMessage `json:"_meta"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil {
		s.fail(req.ID, jsonrpc.CodeInvalidParams, fmt.Sprintf("tools/call: %v", err))
		return
	}
	raw, named := p.Meta[engine.ToolSessionMeta]
	if !named {
		s.fail(req.ID, jsonrpc.CodeInvalidParams, fmt.Sprintf("tools/call names no session in _meta[%q]", engine.ToolSessionMeta))
		return
	}
	var ref engine.SessionRef
	if err := json.Unmarshal(raw, &ref); err != nil {
		s.fail(req.ID, jsonrpc.CodeInvalidParams, fmt.Sprintf("tools/call: _meta[%q]: %v", engine.ToolSessionMeta, err))
		return
	}
	sess := s.session(ref.SessionID)
	if sess == nil {
		s.fail(req.ID, jsonrpc.CodeInvalidParams, fmt.Sprintf("tools/call: no session %q is open", ref.SessionID))
		return
	}
	c, err := sess.toolsAt(ref.Generation)
	if err != nil {
		var refusal *jsonrpc.Error
		if errors.As(err, &refusal) {
			s.fail(req.ID, refusal.Code, refusal.Message)
		} else {
			s.fail(req.ID, jsonrpc.CodeInternalError, err.Error())
		}
		return
	}
	c.forward(req)
}

func (sess *session) toolsAt(generation engine.Generation) (*toolConn, error) {
	sess.mu.Lock()
	if sess.closed {
		sess.mu.Unlock()
		return nil, invalid("tools/call: session %s is closed", sess.id)
	}
	if err := engine.CheckGeneration(sess.generation, generation, false); err != nil {
		sess.mu.Unlock()
		return nil, invalid("tools/call: %v", err)
	}
	c := sess.tools
	socket := sess.running.SocketPath
	sess.mu.Unlock()
	if c != nil {
		return c, nil
	}
	sess.dialing.Lock()
	defer sess.dialing.Unlock()
	sess.mu.Lock()
	c = sess.tools
	sess.mu.Unlock()
	if c != nil {
		return c, nil
	}
	c, err := sess.server.dial(sess.ctx, socket)
	if err != nil {
		return nil, err
	}
	sess.server.mu.Lock()
	hello := sess.server.hello
	sess.server.mu.Unlock()
	if hello == nil {
		hello = defaultHello
	}
	if err := c.handshake(sess.ctx, hello); err != nil {
		c.close()
		return nil, err
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.closed {
		c.close()
		return nil, invalid("tools/call: session %s is closed", sess.id)
	}
	sess.tools = c
	return c, nil
}

func (s *server) cancelCall(req *jsonrpc.Request) {
	if req != nil {
		return
	}
	var p struct {
		RequestID json.RawMessage `json:"requestId"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil || len(p.RequestID) == 0 {
		return
	}
	var key bytes.Buffer
	if err := json.Compact(&key, p.RequestID); err != nil {
		return
	}
	s.mu.Lock()
	c := s.calls[key.String()]
	delete(s.calls, key.String())
	s.mu.Unlock()
	if c == nil {
		return
	}
	c.mu.Lock()
	delete(c.inflight, key.String())
	c.mu.Unlock()
	if err := c.conn.Write(s.ctx, req); err != nil {
		s.log.Warn("the tools did not take a cancellation", "error", err)
	}
}
