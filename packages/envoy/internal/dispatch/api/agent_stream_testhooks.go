//go:build testhooks

package api

import (
	"encoding/json"
	"io"
	"net/http"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// publishFrameResponderInput is the body of POST
// /api/v1/agents/{session_id}/stream/_test/publish under `?as=responder`.
type publishFrameResponderInput struct {
	Responding bool `json:"responding"`
}

// agentStreamHook is the in-process source a test hook publishes into (agentstream.Memory), which
// a process with test hooks and no NATS serves its viewers from. hookAgentStream finds it in the
// deps.
type agentStreamHook interface {
	Publish(sessionID string, frame agentstream.Frame)
	SetReplay(sessionID string, frame agentstream.Frame)
	SetResponder(sessionID string, responding bool)
	Drop(sessionID string)
}

// hookAgentStream is source as the in-process source a test hook publishes into, and true, when
// source is one (agentstream.Memory); a relay that takes frames from sessions is not.
func hookAgentStream(source agentstream.Source) (agentStreamHook, bool) {
	if memory, ok := source.(*agentstream.Memory); ok {
		return memory, true
	}
	return nil, false
}

// publishAgentStreamFrame injects one frame into a session's viewers on every process. Mounted
// only with Deps.TestHooks.Enabled: the e2e harness runs Dispatch with NATS disabled, so a browser
// test of the conversation view has no session and no bus to take frames from, and each process
// serves its viewers from an in-process source of its own (runTestHookEverywhere carries the
// frame to each). Whether this deployment's relay takes frames from a test hook at all is judged
// here, on the process the call reached.
func (s *server) publishAgentStreamFrame(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.actingPerson(w, r); !ok {
		return
	}
	if _, ok := hookAgentStream(s.deps.AgentStream); !ok {
		writeError(w, r, apicode.StreamUnavailable,
			"this deployment's relay takes frames from sessions, not from a test hook")
		return
	}
	frame, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxJSONRequestBytes))
	if err != nil {
		writeError(w, r, apicode.FrameInput, "could not read the frame")
		return
	}
	// A frame is JSON text, and a notification carries text: a byte sequence that is not UTF-8
	// would reach the other processes altered rather than as it was sent.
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
	switch as := r.URL.Query().Get("as"); as {
	case "replay":
		call.As, call.Frame = as, string(frame)
	case "drop":
		// Ends every agent view of this session as dropped, as a lost connection does. The page
		// subscribes again, which asks the session for its replay again and rebuilds the whole
		// transcript from whatever `as=replay` set by then.
		call.As = as
	case "responder":
		// Whether anyone is on the session's control subject, with no history behind it: a live
		// session that has produced nothing, or one whose plugin cannot stream at all.
		var body publishFrameResponderInput
		if err := json.Unmarshal(frame, &body); err != nil {
			writeError(w, r, apicode.FrameInput, "responder takes {\"responding\": bool}")
			return
		}
		// This body is the test's alone, so a member it does not declare is a mistake in the
		// test and is refused by name, as every test hook's body is (decodeJSONTestHook).
		if err := refuseUndeclaredMembers(&body, frame); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		call.As, call.Responding = as, body.Responding
	default:
		call.Frame = string(frame)
	}
	s.runTestHookEverywhere(w, r, call)
}
