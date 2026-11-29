package api

import (
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const codeAccessAccountRequired = "ACCESS_ACCOUNT_REQUIRED"

type personAccessAnswerParams struct {
	Person string `query:"person" required:"true"`
}

type projectAccessAnswerParams struct {
	Person string `query:"person"`
}

// accessAnswerQuery admits only configured service accounts before reading the query or database.
// A broker token can name a service but also proves a session. It is not a service-account token.
func (s *server) accessAnswerQuery(w http.ResponseWriter, r *http.Request, personRequired bool) (*store.Pool, string, bool) {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, err)
		return nil, "", false
	}
	cred := actor.Credential
	if actor.Service == nil || actor.Kind != "" || actor.Owner != nil || cred == nil ||
		cred.Session != "" || cred.TokenID != "" || !slices.Contains(s.deps.AccessAccounts, *actor.Service) {
		writeError(w, codeAccessAccountRequired, http.StatusForbidden,
			"this route requires a verified service account listed in DISPATCH_ACCESS_ACCOUNTS")
		return nil, "", false
	}
	person := strings.TrimSpace(r.URL.Query().Get("person"))
	if personRequired && person == "" {
		writeError(w, "INVALID_QUERY", http.StatusBadRequest, "person is required")
		return nil, "", false
	}
	if s.deps.System == nil || s.deps.System.Pool == nil {
		writeError(w, "DATABASE_UNAVAILABLE", http.StatusServiceUnavailable, "database unavailable")
		return nil, "", false
	}
	return s.deps.System.Pool, person, true
}

// getProjectAccessAnswer reads a project's visibility to the named person, or to no person.
func (s *server) getProjectAccessAnswer(w http.ResponseWriter, r *http.Request) {
	pool, person, ok := s.accessAnswerQuery(w, r, false)
	if !ok {
		return
	}
	answer, err := access.Answer(r.Context(), pool, r.PathValue("key"), person)
	if err != nil {
		s.writeAccessError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}

// getPersonAccessAnswer reads the person's member kind and the database time of that read.
func (s *server) getPersonAccessAnswer(w http.ResponseWriter, r *http.Request) {
	pool, person, ok := s.accessAnswerQuery(w, r, true)
	if !ok {
		return
	}
	answer, err := access.PersonAnswer(r.Context(), pool, person)
	if err != nil {
		s.writeHandlerError(w, err)
		return
	}
	// Dispatch does not hold any person's credentials.
	held := false
	answer.Held = &held
	WriteJSON(w, http.StatusOK, answer)
}
