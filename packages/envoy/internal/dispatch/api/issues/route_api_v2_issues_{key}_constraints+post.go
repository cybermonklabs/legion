package issues

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/constraints", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Write one constraint under the issue, {standard, reference} or {measurement, value, taken_where}, " +
			"with visibility?: what forced a requirement from outside the conversation, a standard with its reference or a " +
			"measurement with its value and where it was taken. A body that is neither shape, leaves a field of its shape " +
			"blank or names fields of both is 400 CONSTRAINT_INPUT. A visibility other than project and author is 400 " +
			"INVALID_ATTRIBUTE_VALUE, and author is 403 AUTHOR_NAMES_NOBODY on a credential that proves no author. An issue " +
			"that does not exist, and one the caller may not see, are the same 404 ISSUE_NOT_FOUND. A refused write stores " +
			"nothing, and the write appends no event. A requirement points at the constraint through POST " +
			"/api/v2/issues/{key}/nodes/{id}/pointers (constrained_by). Answers 201 with the constraint as GET " +
			"/api/v2/issues/{key}/constraints lists it.",
		Handler:  (&Server{Server: s}).writeConstraintV2,
		Resource: "constraints", Kind: routing.KindCollection,
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: constraintInput{}},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: constraintRead{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		WithholdsStoredSuccess: func(r *http.Request, stored []byte) (bool, error) {
			return withholdsStoredConstraint(s, r, stored)
		},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, documentkit.IssueMissingRefusal,
			{Condition: apicode.ConstraintInputInvalid, Code: apicode.ConstraintInput},
			nodeAttributeInvalidRefusal, authorProvedRefusal,
		},
		RefusalForm: routing.RefusalProblem,
	}
})
