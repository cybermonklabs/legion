package api

import (
	"errors"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslist"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type projectAccessAnswerQuery struct {
	Person string `query:"person"`
}

type personAccessAnswerQuery struct {
	Person string `query:"person" required:"true"`
}

func (s *server) getProjectAccessAnswer(w http.ResponseWriter, r *http.Request) {
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	person := strings.TrimSpace(core.V2Query[projectAccessAnswerQuery](r).Person)
	answer, err := access.Answer(r.Context(), pool, r.PathValue("key"), person)
	if err != nil {
		s.writeAccessError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *server) getPersonAccessAnswer(w http.ResponseWriter, r *http.Request) {
	person := strings.TrimSpace(core.V2Query[personAccessAnswerQuery](r).Person)
	if person == "" {
		core.WriteError(w, r, apicode.InvalidQuery, "person is required: the email of the person whose member kind is asked")
		return
	}
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer, err := access.PersonAnswer(r.Context(), pool, person)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	held := false
	answer.Held = &held
	core.WriteJSON(w, http.StatusOK, answer)
}

type accessListQuestion struct {
	Challenge string            `json:"challenge" required:"true"`
	Record    accesswire.Record `json:"record,omitzero"`
}

type accessListAnswer accesswire.Answer

func (s *server) askForAccessList(w http.ResponseWriter, r *http.Request) {
	question := accesswire.Question(core.V2Body[accessListQuestion](r))
	if question.Challenge == "" {
		core.WriteError(w, r, apicode.InvalidBody, "challenge is required: a random text that no earlier question had")
		return
	}
	answer, err := s.Deps.AccessList.Answer(r.Context(), question)
	switch {
	case errors.Is(err, accesslist.ErrLocked):
		core.WriteError(w, r, apicode.AccessListLocked, err.Error())
	case errors.Is(err, accesslist.ErrNotKept), errors.Is(err, accesslist.ErrPassHeld), errors.Is(err, accesslist.ErrStopped):
		core.WriteError(w, r, apicode.AccessListUnavailable, err.Error())
	case err != nil:
		s.WriteHandlerError(w, r, err)
	default:
		core.WriteJSON(w, http.StatusOK, accessListAnswer(answer))
	}
}
