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

type publishFrameResponderInput struct {
	Responding bool `json:"responding"`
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
	default:
		call.Frame = string(frame)
	}
	s.runTestHookEverywhere(w, r, call)
}
