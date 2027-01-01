package checks

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodDelete, Pattern: "/projects/{key}/architecture-sources/{owner}/{repo}", Caller: routing.Caller{Kind: routing.CallerSettingsOrController}, Versions: routing.OnlyV2,
		Sight: routing.SightProjectSettings,
		Description: "Remove one architecture source of a project and the components it projected, a bearer naming " +
			"its session in actor; the other sources' components stay. Appends settings.architecture_source.updated " +
			"with deleted true. 204. A repository that is not owner/name is 400 SOURCE_INPUT, one the project has no " +
			"source from 404 SOURCE_NOT_FOUND; 404 PROJECT_NOT_FOUND for a project that does not exist. Needs " +
			"the settings scope, as every write of a setting does (403 OAUTH_SCOPE_REQUIRED otherwise).",
		Going:    goingapi.Declared{Row: "Remove an architecture source of", Heading: "Remove {owner}/{repo} as an architecture source of {key}", Words: goingSourceWords, Example: "stop using acme/billing as an architecture source of WEB"},
		Handler:  (&Server{Server: s}).deleteArchitectureSourceV2,
		Resource: "architecture-sources", Kind: routing.KindItem, Key: "{owner}/{repo}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: core.ActorInput{}, Optional: true},
		Shape: core.RouteShape{Status: http.StatusNoContent},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathProject,
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, core.ProjectMissingRefusal, core.SourceInputRefusal, sourceMissingRefusal},
		RefusalForm: routing.RefusalProblem,
	}
})
