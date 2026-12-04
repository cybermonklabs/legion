package api

import (
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type personAccessAnswerParams struct {
	Person string `query:"person" required:"true"`
}

type projectAccessAnswerParams struct {
	Person string `query:"person"`
}

// isAccessAccount is whether actor is a verified service account that Deps.AccessAccounts lists:
// a service actor that acts for no person, owns nothing, and proves no session and no personal
// token. A broker-issued token can name a service as well, but it proves a session, so it is no
// service account's token. It is the check of the access answers' caller rule
// (callerAccessAccount, gateCallerRule).
func (s *server) isAccessAccount(actor model.Actor) bool {
	cred := actor.Credential
	return actor.Service != nil && actor.Kind == "" && actor.Owner == nil && cred != nil &&
		cred.Session == "" && cred.TokenID == "" && slices.Contains(s.deps.AccessAccounts, *actor.Service)
}

// accessAnswerQuery is the person an access answer is read for and the system pool it is read
// on. Its route's caller rule has admitted a configured service account alone before anything
// reads the query or the database (callerAccessAccount).
func (s *server) accessAnswerQuery(w http.ResponseWriter, r *http.Request, person string, personRequired bool) (*store.Pool, string, bool) {
	person = strings.TrimSpace(person)
	if personRequired && person == "" {
		writeError(w, r, apicode.InvalidQuery, "person is required")
		return nil, "", false
	}
	if s.deps.System == nil || s.deps.System.Pool == nil {
		writeError(w, r, apicode.DatabaseUnavailable, "database unavailable")
		return nil, "", false
	}
	return s.deps.System.Pool, person, true
}

// getProjectAccessAnswer reads a project's visibility to the named person, or to no person.
func (s *server) getProjectAccessAnswer(w http.ResponseWriter, r *http.Request) {
	s.getProjectAccessAnswerFrom(w, r, r.URL.Query().Get("person"))
}

func (s *server) getProjectAccessAnswerV2(w http.ResponseWriter, r *http.Request) {
	s.getProjectAccessAnswerFrom(w, r, v2Query[projectAccessAnswerParams](r).Person)
}

func (s *server) getProjectAccessAnswerFrom(w http.ResponseWriter, r *http.Request, requested string) {
	pool, person, ok := s.accessAnswerQuery(w, r, requested, false)
	if !ok {
		return
	}
	answer, err := access.Answer(r.Context(), pool, r.PathValue("key"), person)
	if err != nil {
		s.writeAccessError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}

// getPersonAccessAnswer reads the person's member kind and the database time of that read.
func (s *server) getPersonAccessAnswer(w http.ResponseWriter, r *http.Request) {
	pool, person, ok := s.accessAnswerQuery(w, r, v2Query[personAccessAnswerParams](r).Person, true)
	if !ok {
		return
	}
	answer, err := access.PersonAnswer(r.Context(), pool, person)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// Dispatch does not hold any person's credentials.
	held := false
	answer.Held = &held
	WriteJSON(w, http.StatusOK, answer)
}
