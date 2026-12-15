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
	// A session whose conversation the caller may not read is answered as one nobody answers for
	// and is asked nothing; every answer above is the same for it as for such a session.
	hidden, err := s.sessionContentHidden(r, sessionID)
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
	switch {
	case r.Context().Err() != nil:
		return
	case errors.Is(err, agentstream.ErrNoResponder) || errors.Is(err, context.DeadlineExceeded):
	case err != nil:
		writeError(w, r, apicode.StreamUnavailable, "the agent conversation relay could not request history")
		return
	case agentstream.ValidHistoryPage(frame, sessionID):
		// The page holds what the session read while the request waited, and a write that
		// placed the session in a project the caller does not see may have committed meanwhile,
		// so the rule is asked again before the page goes out.
		if hidden, err = s.sessionContentHidden(r, sessionID); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if hidden {
			break
		}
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
