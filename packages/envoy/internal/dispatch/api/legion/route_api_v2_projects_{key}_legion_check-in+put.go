package legion

import (
	"net/http"
	"slices"

	legionwire "github.com/sjawhar/envoy/dispatchwire/legion"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/projects/{key}/legion/check-in", Versions: routing.OnlyV2,
		Caller: routing.Caller{Kind: routing.CallerProjectDaemon}, Sight: routing.SightPath,
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathProject, ProjectScopedCallers: true,
		Description: "Record the current project daemon's check-in and renew its 90-second lease. " +
			"Dispatch returns 204 if there is no work, or 200 with one snapshot upload's request ID and deadline.",
		Handler: (&Server{Server: s}).putCheckIn, Resource: "check-in", Kind: routing.KindSingleton,
		Body: routing.RequestBody{Kind: routing.BodyJSON, Type: legionwire.CheckIn{}},
		Shape: core.RouteShape{Status: http.StatusNoContent, Also: []routing.StatusBody{
			{Status: http.StatusOK, Body: legionwire.StateReadGrant{}},
		}},
		BodyLimit: core.BodyLimitOf(checkInMaxBytes, checkInTooLarge),
		Refusals: slices.Concat(core.HandlerJSONBodyRefusals, []apicode.Refusal{
			core.ProjectMissingRefusal,
			{Condition: apicode.RoleHolderNotTheDaemon, Code: apicode.RoleHolderForbidden},
			stateReadInputRefusal, stateReadUnavailableRefusal,
			{Condition: apicode.BodyTooLarge, Code: apicode.RequestTooLarge},
		}),
		Undecoded: true, UnbufferedBody: true, NoRequestKey: true, NoWriteRecipients: true,
		NoCommand:   "program-only:legion-state-read",
		GoingExempt: "only the project's Legion daemon checks in",
	}
})
