package omp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/agenthost/abi/engine"
)

var errClosed = errors.New("the session is closed")

type frame struct {
	id      string
	message abi.Message
	settled func(abi.Evidence)
	sentAt  engine.Generation
}

type session struct {
	server *server
	id     string
	ctx    context.Context
	cancel context.CancelFunc
	opened chan struct{}

	mu         sync.Mutex
	generation engine.Generation
	spec       Spec
	running    Session
	closed     bool
	frames     []*frame
	tools      *toolConn
	dialing    sync.Mutex
}

func specOf(id, dir, title string, seen []string, sources []abi.Source, capabilities []string) Spec {
	return Spec{SessionID: id, Dir: dir, Title: title, SeenEventIDs: seen, Sources: sources, Capabilities: capabilities}
}

func (s *server) session(id string) *session {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessions[id]
}

func (s *server) open(params json.RawMessage) (any, error) {
	var p engine.OpenParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, invalid("session/open: %v", err)
	}
	if p.SessionID == "" {
		return nil, invalid("session/open names no session")
	}
	if p.ProtocolMajor != engine.ProtocolMajor {
		return nil, invalid("session/open asks for engine protocol %d; this agent-host speaks %d", p.ProtocolMajor, engine.ProtocolMajor)
	}
	spec := specOf(p.SessionID, p.Dir, p.Title, p.SeenEventIDs, p.Sources, p.Capabilities)
	if existing := s.session(p.SessionID); existing != nil {
		return existing.rebind(p.Generation, spec)
	}
	if err := engine.CheckGeneration(0, p.Generation, true); err != nil {
		return nil, invalid("session/open: %v", err)
	}
	ctx, cancel := context.WithCancel(s.ctx)
	sess := &session{server: s, id: p.SessionID, ctx: ctx, cancel: cancel, opened: make(chan struct{}), generation: p.Generation, spec: spec}
	running, err := s.options.Open(ctx, spec, sess)
	if err != nil {
		sess.mu.Lock()
		sess.closed = true
		sess.mu.Unlock()
		cancel()
		close(sess.opened)
		return nil, fmt.Errorf("open session %s: %w", p.SessionID, err)
	}
	sess.running = running
	s.mu.Lock()
	s.sessions[p.SessionID] = sess
	s.mu.Unlock()
	return deferredOpen{sess: sess, result: sess.result(p.Generation)}, nil
}

type deferredOpen struct {
	sess   *session
	result engine.OpenResult
}

func (s *session) result(generation engine.Generation) engine.OpenResult {
	return engine.OpenResult{
		SessionRef:    engine.SessionRef{SessionID: s.id, Generation: generation},
		ProtocolMajor: engine.ProtocolMajor,
		Capabilities:  []string{engine.CapabilitySessionGeneration, engine.CapabilityFrameCommit},
		SocketPath:    s.running.SocketPath,
	}
}

func (s *server) rebind(params json.RawMessage) (any, error) {
	var p engine.RebindParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, invalid("session/rebind: %v", err)
	}
	sess := s.session(p.SessionID)
	if sess == nil {
		return nil, invalid("session/rebind: no session %q is open", p.SessionID)
	}
	return sess.rebind(p.Generation, specOf(p.SessionID, p.Dir, p.Title, p.SeenEventIDs, p.Sources, p.Capabilities))
}

func (s *session) rebind(generation engine.Generation, spec Spec) (any, error) {
	s.mu.Lock()
	if err := engine.CheckGeneration(s.generation, generation, true); err != nil {
		s.mu.Unlock()
		return nil, invalid("session/rebind: %v", err)
	}
	s.generation, s.spec = generation, spec
	rebind := s.running.Rebind
	s.mu.Unlock()
	if rebind != nil {
		if err := rebind(s.ctx, spec); err != nil {
			s.server.log.Warn("the host did not take a rebind", "session", s.id, "error", err)
		}
	}
	return deferredRebind{sess: s, result: s.result(generation)}, nil
}

type deferredRebind struct {
	sess   *session
	result engine.OpenResult
}

func (s *server) close(params json.RawMessage) (any, error) {
	var ref engine.SessionRef
	if err := json.Unmarshal(params, &ref); err != nil {
		return nil, invalid("session/close: %v", err)
	}
	sess := s.session(ref.SessionID)
	if sess == nil {
		return nil, invalid("session/close: no session %q is open", ref.SessionID)
	}
	sess.mu.Lock()
	if err := engine.CheckGeneration(sess.generation, ref.Generation, false); err != nil {
		sess.mu.Unlock()
		return nil, invalid("session/close: %v", err)
	}
	sess.mu.Unlock()
	s.mu.Lock()
	if s.sessions[ref.SessionID] == sess {
		delete(s.sessions, ref.SessionID)
	}
	s.mu.Unlock()
	sess.end()
	return engine.Empty{}, nil
}

func (s *session) end() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.frames = nil
	tools := s.tools
	s.tools = nil
	done := s.running.Done
	s.mu.Unlock()
	s.cancel()
	if tools != nil {
		tools.close()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(closeBudget):
			s.server.log.Warn("a closed session did not stop in time", "session", s.id)
		}
	}
}

func (s *server) commit(params json.RawMessage) (any, error) {
	var p engine.FrameCommitParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, invalid("frame/commit: %v", err)
	}
	switch p.Evidence.Status {
	case abi.Applied, abi.AlreadyApplied, abi.Waiting:
	default:
		return nil, invalid("frame/commit: evidence %q is not applied, already-applied or waiting", p.Evidence.Status)
	}
	sess := s.session(p.SessionID)
	if sess == nil {
		return nil, invalid("frame/commit: no session %q is open", p.SessionID)
	}
	sess.mu.Lock()
	if err := engine.CheckGeneration(sess.generation, p.Generation, false); err != nil {
		sess.mu.Unlock()
		return nil, invalid("frame/commit: %v", err)
	}
	at := slices.IndexFunc(sess.frames, func(f *frame) bool { return f.id == p.FrameID })
	if at < 0 {
		sess.mu.Unlock()
		return nil, invalid("frame/commit: frame %q of session %s is not open", p.FrameID, p.SessionID)
	}
	f := sess.frames[at]
	if p.Evidence.Status != abi.Waiting {
		sess.frames = slices.Delete(sess.frames, at, at+1)
	}
	sess.mu.Unlock()
	f.settled(p.Evidence)
	return engine.Empty{}, nil
}

func (s *session) Deliver(ctx context.Context, m abi.Message, settled func(abi.Evidence)) error {
	select {
	case <-s.opened:
	case <-ctx.Done():
		return ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errClosed
	}
	f := &frame{id: s.server.nextFrameID(), message: m, settled: settled, sentAt: s.generation}
	if err := s.server.notify(string(engine.FrameDeliver), engine.FrameParams{
		SessionRef: engine.SessionRef{SessionID: s.id, Generation: s.generation}, FrameID: f.id, Message: m,
	}); err != nil {
		return fmt.Errorf("send frame of message %s: %w", m.ID, err)
	}
	s.frames = append(s.frames, f)
	settled(abi.Evidence{Status: abi.Applied})
	return nil
}

func (s *session) Withdraw(id string, why string) {
	<-s.opened
	s.mu.Lock()
	defer s.mu.Unlock()
	at := slices.IndexFunc(s.frames, func(f *frame) bool { return f.message.ID == id })
	if at < 0 {
		return
	}
	f := s.frames[at]
	s.frames = slices.Delete(s.frames, at, at+1)
	if err := s.server.notify(string(engine.FrameWithdraw), engine.WithdrawParams{
		SessionRef: engine.SessionRef{SessionID: s.id, Generation: s.generation}, FrameID: f.id, Why: why,
	}); err != nil {
		s.server.log.Warn("the pipe did not take a withdrawal", "session", s.id, "frame", f.id, "error", err)
	}
}

func (s *session) Sources(context.Context) ([]abi.Source, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.spec.Sources), nil
}

func (s *session) resend() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, f := range s.frames {
		if f.sentAt >= s.generation {
			continue
		}
		f.sentAt = s.generation
		if err := s.server.notify(string(engine.FrameDeliver), engine.FrameParams{
			SessionRef: engine.SessionRef{SessionID: s.id, Generation: s.generation}, FrameID: f.id, Message: f.message,
		}); err != nil {
			s.server.log.Warn("the pipe did not take a frame again", "session", s.id, "frame", f.id, "error", err)
			return
		}
	}
}
