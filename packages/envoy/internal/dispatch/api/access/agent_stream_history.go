package access

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type agentStreamHistoryQuery struct {
	Before string `query:"before" required:"true"`
}

type agentStreamHistoryImage struct {
	Data string `json:"data" description:"One piece of the picture's bytes, base64, at most one page's size."`
	Next string `json:"next,omitempty" description:"The cursor of the picture's next piece, absent on its last piece."`
}

type agentStreamHistoryResponse struct {
	Version   int                      `json:"v"`
	Kind      string                   `json:"kind" enum:"history"`
	SessionID string                   `json:"session_id"`
	Frames    []any                    `json:"frames" nullable:"false"`
	Earlier   string                   `json:"earlier,omitempty"`
	Supported *bool                    `json:"supported,omitempty"`
	Image     *agentStreamHistoryImage `json:"image,omitempty" description:"A piece of a picture, on the answer to a picture's cursor; its frames array is then empty."`
}

func (s *Server) getAgentStreamHistory(w http.ResponseWriter, r *http.Request) {
	s.relayHistoryPage(w, r, apicode.SessionIDInput, apicode.InvalidQuery, apicode.InvalidQuery)
}

func (s *Server) getAgentTranscript(w http.ResponseWriter, r *http.Request) {
	s.relayHistoryPage(w, r, apicode.InvalidInput, apicode.InvalidInput, apicode.CapExceeded)
}

func (s *Server) relayHistoryPage(w http.ResponseWriter, r *http.Request, invalidSession, invalidCursor, longCursor apicode.Code) {
	sessionID, problem := core.AgentStreamSessionID(r.PathValue("session_id"))
	if problem != "" {
		core.WriteError(w, r, invalidSession, problem)
		return
	}
	before := core.V2Query[agentStreamHistoryQuery](r).Before
	if len(before) > contracts.AgentStreamHistoryCursorBytes {
		writeInvalidHistoryCursor(w, r, longCursor)
		return
	}
	if !agentstream.ValidHistoryCursor(before) {
		writeInvalidHistoryCursor(w, r, invalidCursor)
		return
	}
	source := s.Deps.AgentStream
	if source == nil {
		core.WriteError(w, r, apicode.StreamUnavailable, "this deployment has no agent conversation relay (it needs NATS)")
		return
	}
	r, viewer, resolved, err := s.RequestViewerOf(r)
	seen := !resolved
	if err == nil && resolved {
		seen, err = s.readsSessionContent(r.Context(), viewer, sessionID)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var frame agentstream.Frame
	err = agentstream.ErrNoResponder
	if seen {
		ctx, cancel := s.Clock().WithTimeout(WithSocketRequestReader(r.Context(), s.RequestReader(r)), agentStreamReplayTimeout)
		defer cancel()
		frame, err = source.History(ctx, sessionID, before)
	}
	switch {
	case r.Context().Err() != nil:
		return
	case errors.Is(err, agentstream.ErrNoResponder) || errors.Is(err, context.DeadlineExceeded):
	case err != nil:
		core.WriteError(w, r, apicode.StreamUnavailable, "the agent conversation relay could not request history")
		return
	case agentstream.ValidHistoryPage(frame, sessionID):
		if resolved {
			ctx, viewer, err := s.ViewerAfterWait(r.Context())
			if err == nil {
				seen, err = s.readsSessionContent(ctx, viewer, sessionID)
			}
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
		}
		if seen {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "private, no-store")
			_, _ = w.Write(frame)
			return
		}
	}
	if before == contracts.AgentStreamHistoryProbe && optsInToUnsupportedProbe(r) {
		supported := false
		w.Header().Set("Cache-Control", "private, no-store")
		routing.WriteJSON(w, http.StatusOK, agentStreamHistoryResponse{
			Version: contracts.AgentStreamProtocol, Kind: "history", SessionID: sessionID,
			Frames: []any{}, Supported: &supported,
		})
		return
	}
	core.WriteError(w, r, apicode.AgentHistoryNoAnswer, "the session did not answer with a valid history page")
}

func writeInvalidHistoryCursor(w http.ResponseWriter, r *http.Request, code apicode.Code) {
	core.WriteError(w, r, code, fmt.Sprintf("before must be a nonempty cursor of at most %d UTF-8 bytes", contracts.AgentStreamHistoryCursorBytes))
}

func optsInToUnsupportedProbe(r *http.Request) bool {
	values := r.Header.Values(contracts.DispatchAgentHistoryProbeHeader)
	return len(values) == 1 && values[0] == "true"
}
