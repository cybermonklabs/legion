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
}

// agentStreamHistoryResponse declares the HTTP response shape. The handler writes the original
// reply bytes. Individual frames are opaque to the relay, just as on the live socket.
type agentStreamHistoryResponse struct {
	Version   int    `json:"v"`
	Kind      string `json:"kind" enum:"history"`
	SessionID string `json:"session_id"`
	Frames    []any  `json:"frames" nullable:"false"`
	Earlier   string `json:"earlier,omitempty"`
}

// A history page carries the session's raw transcript, as the live agent view does. Ask the same
// sight rule before contacting the session and again after its answer, since a private-project
// tie can commit while History waits. A hidden session gives exactly the no-answer refusal.
func (s *server) getAgentStreamHistory(w http.ResponseWriter, r *http.Request) {
	sessionID, problem := agentStreamSessionID(r.PathValue("session_id"))
	if problem != "" {
		writeError(w, r, apicode.SessionIDInput, problem)
		return
	}
	before := v2Query[agentStreamHistoryQuery](r).Before
	if !agentstream.ValidHistoryCursor(before) {
		writeInvalidHistoryCursor(w, r)
		return
	}
	source := s.deps.AgentStream
	if source == nil {
		writeError(w, r, apicode.StreamUnavailable, "this deployment has no agent conversation relay (it needs NATS)")
		return
	}
	hidden, err := s.agentSessionHidden(r.Context(), sessionID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if hidden {
		writeAgentHistoryNoAnswer(w, r)
		return
	}
	ctx, cancel := s.clock().WithTimeout(r.Context(), agentStreamReplayTimeout)
	defer cancel()
	frame, err := source.History(ctx, sessionID, before)
	if r.Context().Err() != nil {
		return
	}
	hidden, sightErr := s.agentSessionHidden(r.Context(), sessionID)
	if sightErr != nil {
		s.writeHandlerError(w, r, sightErr)
		return
	}
	if hidden {
		writeAgentHistoryNoAnswer(w, r)
		return
	}
	switch {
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
	writeAgentHistoryNoAnswer(w, r)
}

func writeAgentHistoryNoAnswer(w http.ResponseWriter, r *http.Request) {
	writeError(w, r, apicode.AgentHistoryNoAnswer, "the session did not answer with a valid history page")
}

func writeInvalidHistoryCursor(w http.ResponseWriter, r *http.Request) {
	writeError(w, r, apicode.InvalidQuery, fmt.Sprintf("before must be a nonempty cursor of at most %d UTF-8 bytes", contracts.AgentStreamHistoryCursorBytes))
}
