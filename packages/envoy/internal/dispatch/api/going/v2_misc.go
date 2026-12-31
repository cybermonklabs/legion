package going

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var (
	goingRequestMissingRefusal = apicode.Refusal{Condition: apicode.GoingRequestMissing, Code: apicode.GoingRequestNotFound}
)

var (
	goingAskerNamesNobodyRefusal = apicode.Refusal{Condition: apicode.CredentialNamesNobody, Code: apicode.GoingAskerNamesNobody}
	goingWordsBlankRefusal       = apicode.Refusal{Condition: apicode.GoingWordsBlank, Code: apicode.GoingInput}
	bodyProjectMalformedRefusal  = apicode.Refusal{Condition: apicode.BodyProjectMalformed, Code: apicode.InvalidProject}
)

type goingActionsV2Query struct {
	core.PageQuery `dispatch:"private"`
}

func (s *Server) listGoingActionsV2(w http.ResponseWriter, r *http.Request) {
	routing.WriteJSON(w, http.StatusOK, core.PageOf(s.GoingV2.ActionsV2, core.V2Query[goingActionsV2Query](r).PageQuery))
}

func (s *Server) CreateGoingRequestV2(w http.ResponseWriter, r *http.Request) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	s.createGoingRequestFrom(w, r, caller, core.V2Body[createGoingRequestInput](r))
}
