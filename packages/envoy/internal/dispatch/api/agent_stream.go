package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

const (
	agentStreamReplayTimeout = 2 * time.Second
	agentStreamWatchInterval = 10 * time.Second
	agentStreamBufferBytes   = 8 << 20
	agentStreamRetry         = time.Second
)

func agentStreamSessionID(raw string) (string, string) {
	id := strings.TrimSpace(raw)
	if id == "" {
		return "", "session_id is required"
	}
	if _, err := uuid.Parse(id); err != nil {
		return "", "session_id must be a session uuid"
	}
	return id, ""
}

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
	signal(q.wake)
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
	replayUnanswered
	replayAnswered
)

type agentStreamReplay struct {
	frame agentstream.Frame
	state replayAnswer
}

func (s *server) replayAgentStream(
	ctx context.Context, source agentstream.Source, sessionID string,
) agentStreamReplay {
	replayCtx, cancel := s.clock().WithTimeout(ctx, agentStreamReplayTimeout)
	defer cancel()
	replay, err := source.Replay(replayCtx, sessionID)
	switch {
	case errors.Is(err, agentstream.ErrNoResponder):
		return agentStreamReplay{state: replayNoResponder}
	case err != nil:
		return agentStreamReplay{state: replayUnanswered}
	}
	return agentStreamReplay{frame: replay, state: replayAnswered}
}

func responderEvent(responding bool) []byte {
	if responding {
		return []byte(`{"v":1,"responding":true}`)
	}
	return []byte(`{"v":1,"responding":false}`)
}

type publishFrameResponderInput struct {
	Responding bool `json:"responding"`
}

type publishFrameInterruptInput struct {
	V         int      `json:"v"`
	Outcome   string   `json:"outcome"`
	Withdrawn []string `json:"withdrawn"`
	Reason    string   `json:"reason"`
}

func (s *server) publishAgentStreamFrame(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.actingPerson(w, r); !ok {
		return
	}
	if _, ok := s.deps.AgentStream.(*agentstream.Memory); !ok {
		writeError(w, r, apicode.StreamUnavailable,
			"this deployment's relay takes frames from sessions, not from a test hook")
		return
	}
	frame, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxJSONRequestBytes))
	if err != nil {
		writeError(w, r, apicode.FrameInput, "could not read the frame")
		return
	}
	if !utf8.Valid(frame) {
		writeError(w, r, apicode.FrameInput, "a frame is UTF-8 text")
		return
	}
	sessionID, problem := agentStreamSessionID(r.PathValue("session_id"))
	if problem != "" {
		writeError(w, r, apicode.SessionIDInput, problem)
		return
	}
	call := testHookCall{Hook: hookPublishFrame, Session: sessionID}
	query := r.URL.Query()
	switch as := query.Get("as"); as {
	case "replay":
		call.As, call.Frame = as, string(frame)
	case "history":
		before := soleValue(query["before"])
		if !agentstream.ValidHistoryCursor(before) {
			writeInvalidHistoryCursor(w, r)
			return
		}
		call.As, call.Before, call.Frame = as, before, string(frame)
	case "drop":
		call.As = as
	case "responder":
		var body publishFrameResponderInput
		if err := json.Unmarshal(frame, &body); err != nil {
			writeError(w, r, apicode.FrameInput, "responder takes {\"responding\": bool}")
			return
		}
		if err := refuseUndeclaredMembers(&body, frame); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		call.As, call.Responding = as, body.Responding
	case "interrupt":
		if len(frame) > 0 {
			if err := refuseUndeclaredMembers(&publishFrameInterruptInput{}, frame); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			if _, valid := agentstream.ParseInterruptAnswer(frame); !valid {
				writeError(w, r, apicode.FrameInput, "interrupt takes a valid stop answer, or an empty body to reset it")
				return
			}
		}
		call.As, call.Frame = as, string(frame)
	default:
		call.Frame = string(frame)
	}
	s.runTestHookEverywhere(w, r, call)
}
