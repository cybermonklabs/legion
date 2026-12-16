package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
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
		// The page holds what the session read, and while the request waited the caller may have
		// lost sight of the session: a project turned private, a list dropped the caller, or a
		// write placed the session in a project the caller does not see. The viewer the request
		// carries was resolved before all of that, so the rule is asked again under what the
		// caller sees now.
		if hidden, err = s.sessionHiddenNow(r, sessionID); err != nil {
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

// sessionHiddenNow is agentSessionHidden under what the caller of r sees now: its viewer resolved
// again (access.Resolve), not the one r carries, on a context its access-log line is masked from,
// as callerViewer resolves it. A server with no store holds every caller to *model.ServerViewer.
//
// An access change this process hears while the read runs (the live sockets' access epoch, which
// every announcement and every relayed access event moves) may have committed after the snapshot
// the read answered from, so a read that finds the session readable counts only once the epoch
// stood across it; past a move it reads again. A session found hidden is answered at once.
func (s *server) sessionHiddenNow(r *http.Request, sessionID string) (bool, error) {
	if s.deps.Store == nil {
		return false, nil
	}
	caller, _, err := s.optionalActor(r.WithContext(accesslog.Detached(r.Context())))
	if err != nil {
		return false, err
	}
	for {
		epoch := s.liveViewers.epoch.Load()
		viewer, err := access.Resolve(asof.WithoutCut(r.Context()), s.deps.Store.Pool, caller)
		if err != nil {
			return false, err
		}
		hidden, err := s.agentSessionHidden(r.Context(), viewer, sessionID)
		if err != nil || hidden || s.liveViewers.epoch.Load() == epoch {
			return hidden, err
		}
	}
}

func writeAgentHistoryNoAnswer(w http.ResponseWriter, r *http.Request) {
	writeError(w, r, apicode.AgentHistoryNoAnswer, "the session did not answer with a valid history page")
}

func writeInvalidHistoryCursor(w http.ResponseWriter, r *http.Request) {
	writeError(w, r, apicode.InvalidQuery, fmt.Sprintf("before must be a nonempty cursor of at most %d UTF-8 bytes", contracts.AgentStreamHistoryCursorBytes))
}
