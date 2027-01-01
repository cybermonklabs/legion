package conversations

import (
	"net/http"
	"slices"

	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sessionanswers"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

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
	hidden := false
	if err == nil {
		hidden, err = s.refuseAnswersOfAnotherPerson(r.Context(), caller, session)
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
	if !s.recordAnswersRead(w, r, session, hidden) {
		return
	}
	viewer, err := s.ViewerAt(r.Context(), caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	items := []model.SessionAnswer{}
	if !hidden {
		if items, err = sessionanswers.List(r.Context(), s.Deps.Store.Pool, viewer, session, from, query.CommandOutcomes); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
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
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	shapeSessionAnswers(reader, answer.Items)
	reader.Resolve()
	routing.WriteJSON(w, http.StatusOK, answer)
}
