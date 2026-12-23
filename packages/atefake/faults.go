package atefake

import (
	"context"
	"strings"
	"sync"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type fault struct {
	code codes.Code
	lost bool
	gate *Gate
}

// Gate holds the next matching call. Entered closes when the call reaches the
// barrier; releasing or canceling the call does not undo an entered transition.
type Gate struct {
	entered, release chan struct{}
	once             sync.Once
}

func (g *Gate) Entered() <-chan struct{} { return g.entered }
func (g *Gate) Release()                 { g.once.Do(func() { close(g.release) }) }

func methodName(method string) string {
	return method[strings.LastIndexByte(method, '/')+1:]
}

func (s *Server) FailNext(method string, code codes.Code) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := methodName(method)
	f := s.faults[key]
	f.code = code
	s.faults[key] = f
}

func (s *Server) LoseReplyAfterCommit(method string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := methodName(method)
	f := s.faults[key]
	f.lost = true
	s.faults[key] = f
}

func (s *Server) Hold(method string) *Gate {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := methodName(method)
	f := s.faults[key]
	g := &Gate{entered: make(chan struct{}), release: make(chan struct{})}
	f.gate = g
	s.faults[key] = f
	return g
}

func (s *Server) checkContext(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return status.FromContextError(err).Err()
	}
	select {
	case <-s.closed:
		return status.Error(codes.Unavailable, "fake stopped")
	default:
		return nil
	}
}

// begin and commit run under mu. Only the barrier releases mu; a blocked RPC
// must not block observations or unrelated actors.
func call[T any](ctx context.Context, s *Server, method string, begin func() error, commit func() (T, error)) (T, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var zero T
	if err := s.checkContext(ctx); err != nil {
		return zero, err
	}
	f := s.faults[method]
	if f.code != codes.OK {
		code := f.code
		f.code = codes.OK
		s.faults[method] = f
		return zero, status.Errorf(code, "injected %s failure", method)
	}
	if begin != nil {
		if err := begin(); err != nil {
			return zero, err
		}
	}
	if g := f.gate; g != nil {
		f.gate = nil
		s.faults[method] = f
		close(g.entered)
		s.mu.Unlock()
		select {
		case <-g.release:
		case <-ctx.Done():
		case <-s.closed:
		}
		s.mu.Lock()
		if err := s.checkContext(ctx); err != nil {
			return zero, err
		}
	}
	result, err := commit()
	if err == nil {
		if f := s.faults[method]; f.lost {
			f.lost = false
			s.faults[method] = f
			return zero, status.Errorf(codes.Unavailable, "injected lost %s reply after commit", method)
		}
	}
	return result, err
}
