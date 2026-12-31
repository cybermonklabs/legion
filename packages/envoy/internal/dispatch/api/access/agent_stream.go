package access

import (
	"context"
	"errors"

	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const (
	agentStreamReplayTimeout = 2 * time.Second
	agentStreamWatchInterval = 10 * time.Second
	agentStreamBufferBytes   = 8 << 20
	agentStreamRetry         = time.Second
	agentStreamSightTimeout  = 3 * time.Second
)

type agentStreamQueue struct {
	wake     chan struct{}
	overflow chan struct{}

	mu         sync.Mutex
	frames     []agentstream.Frame
	queued     int
	size       int
	overflowed bool
}

func newAgentStreamQueue() *agentStreamQueue {
	return &agentStreamQueue{wake: make(chan struct{}, 1), overflow: make(chan struct{})}
}

func (q *agentStreamQueue) push(frame agentstream.Frame) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.overflowed {
		return
	}
	if q.size+len(frame) > agentStreamBufferBytes {
		q.overflowed = true
		q.frames, q.queued = nil, 0
		close(q.overflow)
		return
	}
	q.frames = append(q.frames, frame)
	q.queued += len(frame)
	q.size += len(frame)
	core.Signal(q.wake)
}

func (q *agentStreamQueue) take() ([]agentstream.Frame, int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	frames, size := q.frames, q.queued
	q.frames, q.queued = nil, 0
	return frames, size
}

func (q *agentStreamQueue) release(size int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.size -= size
}

type replayAnswer int

const (
	replayNoResponder replayAnswer = iota
	replayConnecting
	replayUnanswered
	replayAnswered
)

type AgentStreamReplay struct {
	frame   agentstream.Frame
	state   replayAnswer
	crowded bool
}

func (s *Server) ReplayAgentStream(
	ctx context.Context, source agentstream.Source, sessionID string,
) AgentStreamReplay {
	replayCtx, cancel := s.Clock().WithTimeout(ctx, agentStreamReplayTimeout)
	defer cancel()
	replay, err := source.Replay(replayCtx, sessionID)
	switch {
	case errors.Is(err, agentstream.ErrNoResponder):
		return AgentStreamReplay{state: replayNoResponder}
	case errors.Is(err, agentstream.ErrTooManyViews):
		return AgentStreamReplay{state: replayNoResponder, crowded: true}
	case errors.Is(err, agentstream.ErrConnecting):
		return AgentStreamReplay{state: replayConnecting}
	case err != nil:
		return AgentStreamReplay{state: replayUnanswered}
	}
	return AgentStreamReplay{frame: replay, state: replayAnswered}
}

func responderEvent(responding bool) []byte {
	if responding {
		return []byte(`{"v":1,"responding":true}`)
	}
	return []byte(`{"v":1,"responding":false}`)
}

func (r AgentStreamReplay) responderEvent() []byte {
	if r.crowded {
		return []byte(`{"v":1,"responding":false,"reason":"too_many_views"}`)
	}
	return responderEvent(r.state != replayNoResponder)
}
