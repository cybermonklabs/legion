package access

import (
	"net/http"
	"slices"

	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
)

type agentsV2Query struct {
	core.PageQuery `dispatch:"private"`
}

func (s *Server) listAgentsV2(w http.ResponseWriter, r *http.Request) {
	rows, ok := s.agentRows(w, r)
	if !ok {
		return
	}
	core.WriteJSON(w, http.StatusOK, core.PageOf(rows, core.V2Query[agentsV2Query](r).PageQuery))
}

type sessionAnswersV2Query struct {
	core.PageQuery  `dispatch:"private"`
	From            *time.Time `query:"from"`
	To              *time.Time `query:"to"`
	MaxChars        *int       `query:"max_chars" min:"1" max:"100000"`
	CommandOutcomes bool       `query:"command_outcomes"`
}

type sessionAnswersV2 struct {
	SessionID                                      string     `json:"session_id"`
	From                                           time.Time  `json:"from"`
	To                                             *time.Time `json:"to"`
	core.Page[displaymodel.SessionAnswerWithTrees] `dispatch:"private"`
}

func (s *Server) listSessionAnswersV2(w http.ResponseWriter, r *http.Request) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	session, err := core.RequestSessionID(r)
	if err == nil {
		err = s.refuseAnswersOfAnotherPerson(r.Context(), caller, session)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	query := core.V2Query[sessionAnswersV2Query](r)
	now := time.Now().UTC()
	from := now.Add(-sessionAnswersWindow)
	if query.From != nil {
		if from, err = sessionAnswersStart("from", *query.From, now); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	if query.To != nil && !query.To.After(from) {
		core.WriteError(w, r, apicode.InvalidQuery, "to must be after from")
		return
	}
	viewer, err := s.ViewerAt(r.Context(), caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	items, err := sessionanswers.List(r.Context(), s.Deps.Store.Pool, viewer, session, from, query.CommandOutcomes)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if query.To != nil {
		items = slices.DeleteFunc(items, func(item model.SessionAnswer) bool { return !item.At.Before(*query.To) })
	}
	paged := core.PageOf(items, query.PageQuery)
	if query.MaxChars != nil {
		paged.Items = sessionAnswersWithin(paged.Items, *query.MaxChars)
	}
	answer := sessionAnswersV2{SessionID: session, From: from, To: query.To, Page: core.Page[displaymodel.SessionAnswerWithTrees]{
		Items: displaymodel.SessionAnswersWithTrees(paged.Items), Total: paged.Total, Limit: paged.Limit, Offset: paged.Offset,
	}}
	reader := s.ReadDisplayTrees(r.Context(), core.WantsDisplayTrees(r))
	shapeSessionAnswers(reader, answer.Items)
	reader.Resolve()
	core.WriteJSON(w, http.StatusOK, answer)
}

type usersV2Query struct {
	core.PageQuery `dispatch:"private"`
}

func (s *Server) listUsersV2(w http.ResponseWriter, r *http.Request) {
	users, err := s.signedInUsers(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, core.PageOf(users, core.V2Query[usersV2Query](r).PageQuery))
}
