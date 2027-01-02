package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

const sessionTokensPath = "/v1/session-tokens"

// sessionTokenBody is POST /v1/session-tokens's body: wire.SessionTokenRequest itself, named here because
// the broker's generated HTTP reference documents a route's body from a type this package declares.
type sessionTokenBody = wire.SessionTokenRequest

// sessionTokenResponse is that route's answer, wire.SessionToken itself, named here for the same reason.
type sessionTokenResponse = wire.SessionToken

// issueSessionToken takes the person, the projects and the agent token on Dispatch's word, and the key of
// the session only on the session's own proof. Whether the person's credentials are held is asked here, since
// IssueSessionToken does not ask it.
func (s *server) issueSessionToken(w http.ResponseWriter, r *http.Request, _ string) {
	var body sessionTokenBody
	if !readJSON(w, r, &body, "SESSION_TOKEN_INVALID") || s.refuseHeld(w, r, body.Person) {
		return
	}
	issued, err := s.deps.OAuth.IssueSessionToken(r.Context(), body)
	var unseen *projectaccess.NotVisibleError
	switch {
	case err == nil:
		w.Header().Set("Cache-Control", "no-store")
		var given sessionTokenResponse = issued
		writeJSON(w, http.StatusOK, given)
	case errors.Is(err, oauth.ErrSessionTokenInvalid):
		writeError(w, http.StatusBadRequest, "SESSION_TOKEN_INVALID", err.Error())
	case errors.Is(err, oauth.ErrSessionProof):
		writeError(w, http.StatusBadRequest, "SESSION_PROOF_INVALID", oauth.ErrSessionProof.Error())
	case errors.Is(err, oauth.ErrAgentTokenOver):
		writeError(w, http.StatusForbidden, "AGENT_TOKEN_ENDED", oauth.ErrAgentTokenOver.Error())
	case errors.Is(err, oauth.ErrSessionTaken):
		writeError(w, http.StatusConflict, "SESSION_TAKEN", oauth.ErrSessionTaken.Error())
	case errors.Is(err, oauth.ErrNoNativePath):
		writeError(w, http.StatusConflict, "NATIVE_PATH_REQUIRED", oauth.ErrNoNativePath.Error())
	case errors.As(err, &unseen):
		writeError(w, http.StatusForbidden, "PROJECT_NOT_VISIBLE", "the token names a project that its person cannot see: "+unseen.Project)
	case errors.Is(err, projectaccess.ErrListRequired):
		writeError(w, http.StatusBadRequest, "PROJECTS_REQUIRED", "the person is a limited member, whose token has to name its projects")
	case errors.Is(r.Context().Err(), context.Canceled):
		answer.FromWriter(w).NoteCallerEnded()
		writeError(w, http.StatusServiceUnavailable, "REQUEST_ENDED", "the request ended before the token was made; send it again with a new proof")
	case errors.Is(err, oauth.ErrSessionTokenLater):
		logUnavailable("give a session its token", err)
		writeError(w, http.StatusServiceUnavailable, "TRY_AGAIN", oauth.ErrSessionTokenLater.Error())
	case errors.Is(err, oauth.ErrAccessUnread):
		writeUnavailable(w, "PROJECT_ACCESS_UNAVAILABLE", "ask Dispatch what a session's person may see", err)
	default:
		writeUnavailable(w, "DATABASE_UNAVAILABLE", "give a session its token", err)
	}
}
