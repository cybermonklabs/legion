package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchops/earlierwork"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPut,
	Pattern: "/api/v1/issues/{key}/steps/{id}/commit-set",
	Caller:  routing.Caller{Kind: routing.CallerStepWriter, Record: "a step record"},
	Sight:   routing.SightPath, FullMembersOnly: true,
	Description: earlierwork.StepCommitsText(apicode.NULCharacter.V1Name()),
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).putIssueStepCommits(arg0, arg1)
	},
	GoingExempt: goingWriteLegionRecord,
	Successor:   core.SuccessorIs(http.MethodPut, "/issues/{key}/steps/{id}/commit-set"),
	WriteClass:  routing.ScopeProject,
	ID:          &routing.IDRoute{Reason: "a step record id: the uuid the Legion daemon derives for one run of one step"},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: model.StepRecord{}, Request: earlierwork.StepCommitsInput{},
	},
})
