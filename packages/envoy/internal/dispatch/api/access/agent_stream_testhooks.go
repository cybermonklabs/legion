//go:build testhooks

package access

import (
	"encoding/json"
	"io"
	"net/http"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/agentstream"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

type publishFrameResponderInput struct {
	Responding bool `json:"responding"`
}

func (s *Server) publishAgentStreamFrame(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ActingPerson(w, r); !ok {
		return
	}
	if _, ok := s.Deps.AgentStream.(*agentstream.Memory); !ok {
		core.WriteError(w, r, apicode.StreamUnavailable,
			"this deployment's relay takes frames from sessions, not from a test hook")
		return
	}
	frame, err := io.ReadAll(http.MaxBytesReader(w, r.Body, core.MaxJSONRequestBytes))
	if err != nil {
		core.WriteError(w, r, apicode.FrameInput, "could not read the frame")
		return
	}
	if !utf8.Valid(frame) {
		core.WriteError(w, r, apicode.FrameInput, "a frame is UTF-8 text")
		return
	}
	sessionID, problem := core.AgentStreamSessionID(r.PathValue("session_id"))
	if problem != "" {
		core.WriteError(w, r, apicode.SessionIDInput, problem)
		return
	}
	call := core.TestHookCall{Hook: core.HookPublishFrame, Session: sessionID}
	query := r.URL.Query()
	switch as := query.Get("as"); as {
	case "replay":
		call.As, call.Frame = as, string(frame)
	case "history":
		before := routing.SoleValue(query["before"])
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
			core.WriteError(w, r, apicode.FrameInput, "responder takes {\"responding\": bool}")
			return
		}
		if err := core.RefuseUndeclaredMembers(&body, frame); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		call.As, call.Responding = as, body.Responding
	default:
		call.Frame = string(frame)
	}
	s.RunTestHookEverywhere(w, r, call)
}
