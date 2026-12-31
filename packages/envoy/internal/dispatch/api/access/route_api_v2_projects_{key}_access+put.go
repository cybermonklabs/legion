package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/projects/{key}/access", Caller: core.CallerRule{Kind: core.CallerPersonApproveForAPI},
		Sight: core.SightPathForAPI, AdminsReach: true,
		Description: "Change the project's visibility, its owner, or both, in one write, as its owner or an administrator " +
			"(DISPATCH_ADMINS), each a full member. An administrator's agent credential writes only a project its own list " +
			"names, whatever its visibility; any other caller who sees the project is 403 PROJECT_OWNER_REQUIRED. " +
			"visibility public shows the project to every full member. visibility private is refused 409 " +
			"PRIVATE_SWITCH_UNAVAILABLE in this release, before the write takes any lock or changes the project: a later release makes a project " +
			"private. owner gives the project to a full member who has signed in (400 OWNER_NOT_ALLOWED otherwise). " +
			"A body that names neither is 400 PROJECT_ACCESS_INPUT. Each change appends project.access_changed naming the caller. " +
			"A value the project has already is no change and writes nothing, except that visibility public cancels a switch " +
			"to private that is not cancelled yet. Answers the project's access as the write left it.",
		Handler:   (&Server{Server: s}).putProjectAccess,
		Body:      core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: projectAccessInput{}},
		Shape:     core.RouteShape{Status: http.StatusOK, Response: model.ProjectAccess{}},
		Scope:     core.ScopeProjectForAPI,
		ProjectOf: core.ProjectPathProjectForAPI,
		Resource:  "access", Kind: core.KindSingletonForAPI,
		Refusals:    projectAccessWriteRefusals(accessOwnerRefusal, privateSwitchRefusal),
		RefusalForm: core.RefusalProblem,
		Going:       goingapi.Declared{Own: goingapi.OwnAccess, People: []string{"owner"}, Row: "Change who may see", Example: "make the WEB project visible to everyone"},
	}
})
