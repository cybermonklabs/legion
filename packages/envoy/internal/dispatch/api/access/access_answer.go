package access

import (
	"net/http"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

type projectAccessAnswerQuery struct {
	Person string `query:"person"`
}

type personAccessAnswerQuery struct {
	Person string `query:"person" required:"true"`
}

func (s *Server) getProjectAccessAnswer(w http.ResponseWriter, r *http.Request) {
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
	routing.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) getPersonAccessAnswer(w http.ResponseWriter, r *http.Request) {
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
	routing.WriteJSON(w, http.StatusOK, answer)
}
