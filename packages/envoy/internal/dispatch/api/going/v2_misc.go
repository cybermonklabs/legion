package going

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var (
	goingRequestMissingRefusal = apicode.Refusal{Condition: apicode.GoingRequestMissing, Code: apicode.GoingRequestNotFound}
)

var (
	goingAskerNamesNobodyRefusal = apicode.Refusal{Condition: apicode.CredentialNamesNobody, Code: apicode.GoingAskerNamesNobody}
	goingWordsBlankRefusal       = apicode.Refusal{Condition: apicode.GoingWordsBlank, Code: apicode.GoingInput}
	bodyProjectMalformedRefusal  = apicode.Refusal{Condition: apicode.BodyProjectMalformed, Code: apicode.InvalidProject}
)

func (s *Server) CreateGoingRequestV2(w http.ResponseWriter, r *http.Request) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	// arch: receives id=web-going at="Dispatch server"
	s.createGoingRequestFrom(w, r, caller, core.V2Body[createGoingRequestInput](r))
}
