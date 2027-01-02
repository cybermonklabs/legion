package issues

import (
	"net/http"

	legionops "github.com/sjawhar/envoy/dispatchops/legion"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/role-failures", Caller: routing.Caller{Kind: routing.CallerLegionDaemon, Record: "the agent failures"}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, FullMembersOnly: true,
		Description: legionops.RecordRoleFailure.Huma.Description,
		Handler:     (&Server{Server: s}).recordRoleFailure,
		Resource:    "role-failures", Kind: routing.KindCollection,
		Body: routing.RequestBody{Kind: routing.BodyJSON, Type: roleFailureInput{}},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: roleFailureRecorded{},
			Also: []routing.StatusBody{{Status: http.StatusOK, Body: roleFailureRecorded{}}}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue, OwnProjectOnly: true,
		NoCommand: "program-only:role-failures",
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, documentkit.IssueMissingRefusal,
			{Condition: apicode.RoleFailureNotTheDaemon, Code: apicode.StepWriter},
			{Condition: apicode.RoleFailureInvalid, Code: apicode.InvalidBody},
		},
	}
})
