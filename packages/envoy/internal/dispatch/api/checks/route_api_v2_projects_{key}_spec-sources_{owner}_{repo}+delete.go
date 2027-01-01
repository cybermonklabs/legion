package checks

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodDelete, Pattern: "/projects/{key}/spec-sources/{owner}/{repo}", Caller: routing.Caller{Kind: routing.CallerSettingsOrController}, Versions: routing.OnlyV2,
		Sight: routing.SightProjectSettings,
		Description: "Remove a repository from a project's spec sources, a bearer naming its session in the session " +
			"query parameter. Appends settings.spec_source.updated with deleted true. 204. A repository that is not " +
			"owner/name is 400 SOURCE_INPUT, one that is no source of the project 404 SOURCE_NOT_FOUND; 404 " +
			"PROJECT_NOT_FOUND for a project that does not exist. Needs the settings scope, as every write of a " +
			"setting does (403 OAUTH_SCOPE_REQUIRED otherwise). A bearer that proves no session and names none is 400 " +
			"ACTOR_KIND, one that names the session of another person 403 ACTOR_SESSION_MISMATCH.",
		Handler:  (&Server{Server: s}).deleteSpecSourceV2,
		Resource: "spec-sources", Kind: routing.KindItem, Key: "{owner}/{repo}",
		Shape: core.RouteShape{Status: http.StatusNoContent},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathProject,
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.ProjectMissingRefusal, core.SourceInputRefusal, specSourceMissingRefusal,
			core.BearerNamesNoSessionRefusal, core.ActingSessionMismatchRefusal,
		},
		RefusalForm: routing.RefusalProblem,
	}
})
