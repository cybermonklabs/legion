// Package omp serves the Oh My Pi engine protocol on one pipe. Every top-level session of one Oh My Pi
// process opens, rebinds and closes over it, receives its frames and commits them, and calls its Envoy
// tools through the MCP server of its own session.
package omp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/agenthost/abi/engine"
)

// Spec is what Oh My Pi states about a session at its open and at each rebind.
type Spec struct {
	SessionID    string
	Dir          string
	Title        string
	SeenEventIDs []string
	Sources      []abi.Source
	Capabilities []string
}

// Session is a running session that Options.Open started.
type Session struct {
	SocketPath string
	Rebind     func(context.Context, Spec) error
	Done       <-chan struct{}
}

// Options are the host components that Serve calls.
type Options struct {
	Open  func(ctx context.Context, spec Spec, sink abi.Sink) (Session, error)
	Tools func(socketPath string) (*mcp.Server, error)
	Log   *slog.Logger
}

const (
	maxLine      = 64 << 20
	closeBudget  = 2 * time.Second
	internalInit = "agent-host/initialize"
)

type server struct {
	ctx     context.Context
	options Options
	log     *slog.Logger
	out     *lineWriter
	frames  atomic.Uint64

	mu        sync.Mutex
	sessions  map[string]*session
	tails     map[string]chan struct{}
	calls     map[string]*toolConn
	catalogue *toolConn
	hello     json.RawMessage
	work      sync.WaitGroup
}

type lineWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (w *lineWriter) write(msg jsonrpc.Message) error {
	data, err := jsonrpc.EncodeMessage(msg)
	if err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	_, err = w.w.Write(append(data, '\n'))
	return err
}

// Serve answers the engine protocol and MCP on in and out until in ends or ctx ends.
func Serve(ctx context.Context, in io.Reader, out io.Writer, options Options) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	log := options.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	s := &server{
		ctx: ctx, options: options, log: log, out: &lineWriter{w: out},
		sessions: map[string]*session{}, tails: map[string]chan struct{}{}, calls: map[string]*toolConn{},
	}
	lines := make(chan []byte)
	ended := make(chan error, 1)
	go func() {
		reader := bufio.NewReaderSize(in, 64<<10)
		for {
			data, err := readLine(reader)
			if len(bytes.TrimSpace(data)) > 0 {
				select {
				case lines <- data:
				case <-ctx.Done():
					return
				}
			}
			if err != nil {
				ended <- err
				return
			}
		}
	}()
	var result error
loop:
	for {
		select {
		case data := <-lines:
			s.handle(data)
		case err := <-ended:
			if !errors.Is(err, io.EOF) {
				result = err
			}
			break loop
		case <-ctx.Done():
			result = ctx.Err()
			break loop
		}
	}
	s.shutdown()
	return result
}

func readLine(reader *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		chunk, err := reader.ReadSlice('\n')
		line = append(line, chunk...)
		if len(line) > maxLine {
			return nil, fmt.Errorf("a line of the pipe is longer than %d bytes", maxLine)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return line, err
	}
}

func (s *server) handle(data []byte) {
	msg, err := jsonrpc.DecodeMessage(data)
	if err != nil {
		s.log.Warn("the pipe sent a line that is not JSON-RPC", "error", err)
		_ = s.out.write(&jsonrpc.Response{Error: &jsonrpc.Error{Code: jsonrpc.CodeParseError, Message: err.Error()}})
		return
	}
	req, ok := msg.(*jsonrpc.Request)
	if !ok {
		return
	}
	switch req.Method {
	case string(engine.SessionOpen), string(engine.SessionRebind), string(engine.SessionClose), string(engine.FrameCommit):
		if req.ID.IsValid() {
			s.inOrder(req)
		}
	case "initialize", "ping", "tools/list", "notifications/initialized":
		s.toCatalogue(req)
	case "tools/call":
		if req.ID.IsValid() {
			s.spawn(func() { s.callTool(req) })
		}
	case "notifications/cancelled":
		s.cancelCall(req)
	default:
		if req.ID.IsValid() {
			s.fail(req.ID, jsonrpc.CodeMethodNotFound, fmt.Sprintf("the method %q is not served here", req.Method))
		}
	}
}

func (s *server) spawn(work func()) {
	s.work.Add(1)
	go func() {
		defer s.work.Done()
		work()
	}()
}

func (s *server) inOrder(req *jsonrpc.Request) {
	var ref engine.SessionRef
	_ = json.Unmarshal(req.Params, &ref)
	s.mu.Lock()
	before := s.tails[ref.SessionID]
	mine := make(chan struct{})
	s.tails[ref.SessionID] = mine
	s.mu.Unlock()
	s.spawn(func() {
		if before != nil {
			<-before
		}
		s.engineRequest(req)
		close(mine)
		s.mu.Lock()
		if s.tails[ref.SessionID] == mine {
			delete(s.tails, ref.SessionID)
		}
		s.mu.Unlock()
	})
}

func (s *server) engineRequest(req *jsonrpc.Request) {
	var result any
	var err error
	switch req.Method {
	case string(engine.SessionOpen):
		result, err = s.open(req.Params)
	case string(engine.SessionRebind):
		result, err = s.rebind(req.Params)
	case string(engine.SessionClose):
		result, err = s.close(req.Params)
	case string(engine.FrameCommit):
		result, err = s.commit(req.Params)
	}
	if err != nil {
		var refusal *jsonrpc.Error
		if errors.As(err, &refusal) {
			s.fail(req.ID, refusal.Code, refusal.Message)
		} else {
			s.fail(req.ID, jsonrpc.CodeInternalError, err.Error())
		}
		return
	}
	switch d := result.(type) {
	case deferredOpen:
		s.reply(req.ID, d.result)
		close(d.sess.opened)
	case deferredRebind:
		s.reply(req.ID, d.result)
		d.sess.resend()
	default:
		s.reply(req.ID, result)
	}
}

func invalid(format string, args ...any) error {
	return &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: fmt.Sprintf(format, args...)}
}

func (s *server) reply(id jsonrpc.ID, result any) {
	data, err := json.Marshal(result)
	if err != nil {
		s.fail(id, jsonrpc.CodeInternalError, err.Error())
		return
	}
	if err := s.out.write(&jsonrpc.Response{ID: id, Result: data}); err != nil {
		s.log.Warn("the pipe did not take an answer", "error", err)
	}
}

func (s *server) fail(id jsonrpc.ID, code int64, message string) {
	if err := s.out.write(&jsonrpc.Response{ID: id, Error: &jsonrpc.Error{Code: code, Message: message}}); err != nil {
		s.log.Warn("the pipe did not take an error answer", "error", err)
	}
}

func (s *server) notify(method string, params any) error {
	data, err := json.Marshal(params)
	if err != nil {
		return err
	}
	return s.out.write(&jsonrpc.Request{Method: method, Params: data})
}

func (s *server) nextFrameID() string {
	return "f" + strconv.FormatUint(s.frames.Add(1), 10)
}

func (s *server) shutdown() {
	s.mu.Lock()
	sessions := make([]*session, 0, len(s.sessions))
	for _, sess := range s.sessions {
		sessions = append(sessions, sess)
	}
	s.sessions = map[string]*session{}
	catalogue := s.catalogue
	s.catalogue = nil
	s.mu.Unlock()
	var ending sync.WaitGroup
	for _, sess := range sessions {
		ending.Go(sess.end)
	}
	ending.Wait()
	if catalogue != nil {
		catalogue.close()
	}
	finished := make(chan struct{})
	go func() {
		s.work.Wait()
		close(finished)
	}()
	select {
	case <-finished:
	case <-time.After(closeBudget):
		s.log.Warn("requests of the pipe were still running when it ended")
	}
}

func idKey(id jsonrpc.ID) string {
	data, _ := json.Marshal(id.Raw())
	return string(data)
}
