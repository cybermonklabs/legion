package api

import (
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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
	http.MethodPost + " /api/v2/access/session-uses",
}

func (s *server) getProjectAccessAnswer(w http.ResponseWriter, r *http.Request) {
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	person := strings.TrimSpace(v2Query[projectAccessAnswerQuery](r).Person)
	answer, err := access.Answer(r.Context(), pool, r.PathValue("key"), person)
	if err != nil {
		s.writeAccessError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}

func (s *server) getPersonAccessAnswer(w http.ResponseWriter, r *http.Request) {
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
