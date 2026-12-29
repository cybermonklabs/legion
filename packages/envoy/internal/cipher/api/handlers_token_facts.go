package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

type tokenFactsBody = oauthwire.TokenFactsRequest

type tokenFactsResponse = oauthwire.TokenFacts

func (s *server) tokenFacts(w http.ResponseWriter, r *http.Request, _ string) {
	var body tokenFactsBody
	if !readJSON(w, r, &body, "INVALID_REQUEST") {
		return
	}
	if len(body.Sessions) == 0 || len(body.Sessions) > oauthwire.MaxTokenFactsSessions {
		writeError(w, http.StatusBadRequest, "SESSIONS_INVALID",
			fmt.Sprintf("sessions holds %d names; a read names 1 to %d, and a caller with more sends them in more than one call", len(body.Sessions), oauthwire.MaxTokenFactsSessions))
		return
	}
	for i, session := range body.Sessions {
		if session == "" || len(session) > oauthwire.MaxTokenFactsSessionBytes || strings.ContainsRune(session, 0) {
			writeError(w, http.StatusBadRequest, "SESSIONS_INVALID",
				fmt.Sprintf("sessions[%d] is not 1 to %d bytes of text without a NUL", i, oauthwire.MaxTokenFactsSessionBytes))
			return
		}
	}
	facts, err := s.deps.OAuth.TokenFacts(r.Context(), body.Sessions)
	if err != nil && errors.Is(r.Context().Err(), context.Canceled) {
		answer.FromWriter(w).NoteCallerEnded()
		writeError(w, http.StatusServiceUnavailable, "REQUEST_ENDED", "the request ended before the token facts were read; send it again")
		return
	}
	if err != nil {
		writeUnavailable(w, "DATABASE_UNAVAILABLE", "read token facts", err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, tokenFactsResponse{Sessions: facts})
}
