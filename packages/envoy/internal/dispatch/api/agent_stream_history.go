package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

type agentStreamHistoryQuery struct {
	// Before is a required, opaque cursor of at most 256 UTF-8 bytes. Use probe to check support.
	Before string `query:"before" required:"true"`
	// AnswerUnsupported, true, answers an unsupported probe with 200 and supported:false.
	// Its presence is valid only beside before=probe, even when false.
	AnswerUnsupported *bool `query:"answer_unsupported"`
}

// agentStreamHistoryResponse declares the HTTP response shape and the unsupported probe answer.
// A valid session reply is written unchanged; individual frames are opaque to the relay.
type agentStreamHistoryResponse struct {
	Version   int    `json:"v"`
	Kind      string `json:"kind" enum:"history"`
	SessionID string `json:"session_id"`
	Frames    []any  `json:"frames" nullable:"false"`
	Earlier   string `json:"earlier,omitempty"`
	Supported *bool  `json:"supported,omitempty"`
}

func (s *server) getAgentStreamHistory(w http.ResponseWriter, r *http.Request) {
	sessionID, problem := agentStreamSessionID(r.PathValue("session_id"))
	if problem != "" {
		writeError(w, r, apicode.SessionIDInput, problem)
		return
	}
	query := v2Query[agentStreamHistoryQuery](r)
	before := query.Before
	if !agentstream.ValidHistoryCursor(before) {
		writeInvalidHistoryCursor(w, r)
		return
	}
	if query.AnswerUnsupported != nil && before != contracts.AgentStreamHistoryProbe {
		writeError(w, r, apicode.InvalidQuery, "answer_unsupported is valid only with before=probe")
		return
	}
	source := s.deps.AgentStream
	if source == nil {
		writeError(w, r, apicode.StreamUnavailable, "this deployment has no agent conversation relay (it needs NATS)")
		return
	}
	ctx, cancel := s.clock().WithTimeout(r.Context(), agentStreamReplayTimeout)
	defer cancel()
	frame, err := source.History(ctx, sessionID, before)
	switch {
	case r.Context().Err() != nil:
		return
	case errors.Is(err, agentstream.ErrNoResponder) || errors.Is(err, context.DeadlineExceeded):
	case err != nil:
		writeError(w, r, apicode.StreamUnavailable, "the agent conversation relay could not request history")
		return
	case agentstream.ValidHistoryPage(frame, sessionID):
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "private, no-store")
		_, _ = w.Write(frame)
		return
	}
	if query.AnswerUnsupported != nil && *query.AnswerUnsupported {
		supported := false
		w.Header().Set("Cache-Control", "private, no-store")
		WriteJSON(w, http.StatusOK, agentStreamHistoryResponse{
			Version: contracts.AgentStreamProtocol, Kind: "history", SessionID: sessionID,
			Frames: []any{}, Supported: &supported,
		})
		return
	}
	writeError(w, r, apicode.AgentHistoryNoAnswer, "the session did not answer with a valid history page")
}

func writeInvalidHistoryCursor(w http.ResponseWriter, r *http.Request) {
	writeError(w, r, apicode.InvalidQuery, fmt.Sprintf("before must be a nonempty cursor of at most %d UTF-8 bytes", contracts.AgentStreamHistoryCursorBytes))
}
