package nodes

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var RoutePostV1IssuesKeyConstraints = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/issues/{key}/constraints", Ended: routing.EndedV1,
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightPath,
	Description: "Write one constraint under the issue, {standard, reference} or {measurement, value, taken_where}, with visibility?: what forced a requirement from outside the conversation, a standard with its reference or a measurement with its value and where it was taken, as attributes of the constraint, placed under the issue by its part_of tuple. A body that is neither shape, leaves a field of its shape blank or names fields of both is 400 CONSTRAINT_INPUT; visibility author is 403 AUTHOR_NAMES_NOBODY on a credential that proves no author; an issue Dispatch does not hold is 404 NOT_FOUND. A refused write stores nothing, and the write appends no event. A requirement points at the constraint through POST /api/v1/issues/{key}/nodes/{id}/pointers (constrained_by). Answers 201 with the constraint as GET /api/v1/issues/{key}/constraints lists it.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).writeConstraint(arg0, arg1)
	},
	Successor:  core.SuccessorIs(http.MethodPost, "/issues/{key}/constraints"),
	WriteClass: routing.ScopeProject,
	Shape: core.RouteShape{
		Status: http.StatusCreated, Response: issuekit.ConstraintRead{}, Request: constraintInput{},
	},
	WithholdsStoredSuccess: withholdsStoredConstraint,
})
