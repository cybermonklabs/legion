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
	Before string `query:"before" required:"true"`
}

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
	reader := s.requestReader(r)
	viewer, err := s.requestViewer(r.Context())
	if err != nil {
		writeError(w, r, apicode.InternalError, "the history request could not verify access to the session")
		return
	}
	reader.Viewer = &viewer
	readerCtx := socketReaderContext(r.Context(), reader)
	allowed, err := s.socketReadsSession(readerCtx, sessionID)
	if err != nil {
		writeError(w, r, apicode.InternalError, "the history request could not verify access to the session")
		return
	}
	ctx, cancel := s.clock().WithTimeout(readerCtx, agentStreamReplayTimeout)
	defer cancel()
	var frame agentstream.Frame
	if allowed {
		frame, err = source.History(ctx, sessionID, before)
	} else {
		err = agentstream.ErrNoResponder
	}
	if err == nil {
		viewer, resolveErr := s.resolveSocketViewer(r.Context(), s.requestReader(r))
		if resolveErr != nil {
			writeError(w, r, apicode.InternalError, "the history request could not verify access to the session")
			return
		}
		rechecked := s.requestReader(r)
		rechecked.Viewer = &viewer
		allowed, resolveErr = s.socketReadsSession(socketReaderContext(r.Context(), rechecked), sessionID)
		if resolveErr != nil {
			writeError(w, r, apicode.InternalError, "the history request could not verify access to the session")
			return
		}
		if !allowed {
			frame, err = nil, agentstream.ErrNoResponder
		}
	}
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
	if before == contracts.AgentStreamHistoryProbe && optsInToUnsupportedProbe(r) {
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

func optsInToUnsupportedProbe(r *http.Request) bool {
	values := r.Header.Values(contracts.DispatchAgentHistoryProbeHeader)
	return len(values) == 1 && values[0] == "true"
}
