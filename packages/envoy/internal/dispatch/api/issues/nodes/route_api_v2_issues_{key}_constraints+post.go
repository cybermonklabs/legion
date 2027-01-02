package nodes

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Going: goingapi.Declared{
			Row: "Record an outside constraint on", Example: "record a constraint: checkout latency measured 900 ms at p95 on the staging load test",
			Words: map[string]string{
				"standard": "standard", "reference": "reference", "measurement": "measurement", "value": "measured value",
				"taken_where": "place of measurement",
			},
		},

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
		Shape: core.RouteShape{Status: http.StatusCreated, Response: issuekit.ConstraintRead{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		WithholdsStoredSuccess: func(r *http.Request, stored []byte) (bool, error) {
			return withholdsStoredConstraint(s, r, stored)
		},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, documentkit.IssueMissingRefusal,
			{Condition: apicode.ConstraintInputInvalid, Code: apicode.ConstraintInput},
			nodeAttributeInvalidRefusal, authorProvedRefusal,
		},
	}
})
