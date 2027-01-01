package checks

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodDelete, Pattern: "/projects/{key}/architecture-sources/{owner}/{repo}", Caller: core.CallerRule{Kind: core.CallerSettingsOrControllerForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightProjectSettingsForAPI,
		Description: "Remove one architecture source of a project and the components it projected, a bearer naming " +
			"its session in actor; the other sources' components stay. Appends settings.architecture_source.updated " +
			"with deleted true. 204. A repository that is not owner/name is 400 SOURCE_INPUT, one the project has no " +
			"source from 404 SOURCE_NOT_FOUND; 404 PROJECT_NOT_FOUND for a project that does not exist. Needs " +
			"the settings scope, as every write of a setting does (403 OAUTH_SCOPE_REQUIRED otherwise).",
		Handler:  (&Server{Server: s}).deleteArchitectureSourceV2,
		Resource: "architecture-sources", Kind: core.KindItemForAPI, Key: "{owner}/{repo}",
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: core.ActorInput{}, Optional: true},
		Shape: core.RouteShape{Status: http.StatusNoContent},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathProjectForAPI,
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, core.ProjectMissingRefusal, core.SourceInputRefusal, architectureSourceMissingRefusal},
		RefusalForm: core.RefusalProblem,
	}
})
