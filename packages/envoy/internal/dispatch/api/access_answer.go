package api

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type projectAccessAnswerQuery struct {
	Person string `query:"person"`
}

type personAccessAnswerQuery struct {
	Person string `query:"person" required:"true"`
}

var accessAnswerRoutes = []string{
	http.MethodGet + " /api/v1/projects/{key}/membership",
	http.MethodGet + " /api/v2/projects/{key}/membership",
	http.MethodGet + " /api/v1/access/person",
	http.MethodGet + " /api/v2/access/person",
}

func (s *server) isAccessAccount(r *http.Request) bool {
	caller, _, err := s.optionalActor(r)
	return err == nil && caller.Service != nil && caller.Owner == nil && caller.Credential != nil &&
		caller.Credential.ServiceAccount &&
		slices.Contains(s.deps.AccessAccounts, ServiceSubject{Issuer: caller.Credential.ServiceAccountIssuer, Subject: *caller.Service})
}

func (s *server) accessAccount(w http.ResponseWriter, r *http.Request) bool {
	if _, _, err := s.optionalActor(r); err != nil {
		s.writeAuthenticationError(w, r, err)
		return false
	}
	if !s.isAccessAccount(r) {
		writeError(w, r, apicode.AccessAccountRequired,
			"only a verified service-account token that DISPATCH_ACCESS_ACCOUNTS names reads the access answers")
		return false
	}
	return true
}

func (s *server) getProjectAccessAnswer(w http.ResponseWriter, r *http.Request) {
	if !s.accessAccount(w, r) {
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	key := r.PathValue("key")
	person := strings.TrimSpace(v2Query[projectAccessAnswerQuery](r).Person)
	answer, err := access.ReadAtServedRevision(r.Context(), s.revisions, pool, key,
		func(answer model.AccessAnswer) int64 { return answer.VisibilityRevision },
		func(ctx context.Context) (model.AccessAnswer, error) { return access.Answer(ctx, pool, key, person) })
	if err != nil {
		s.writeAccessError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}

func (s *server) getPersonAccessAnswer(w http.ResponseWriter, r *http.Request) {
	if !s.accessAccount(w, r) {
		return
	}
	person := strings.TrimSpace(v2Query[personAccessAnswerQuery](r).Person)
	if person == "" {
		writeError(w, r, apicode.InvalidQuery, "person is required: the email of the person whose member kind is asked")
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer, err := access.PersonAnswer(r.Context(), pool, person)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	held := false
	answer.Held = &held
	WriteJSON(w, http.StatusOK, answer)
}
