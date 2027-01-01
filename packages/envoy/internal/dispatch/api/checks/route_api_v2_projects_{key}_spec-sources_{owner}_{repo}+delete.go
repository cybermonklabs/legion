package checks

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodDelete, Pattern: "/projects/{key}/spec-sources/{owner}/{repo}", Caller: core.CallerRule{Kind: core.CallerSettingsOrControllerForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightProjectSettingsForAPI,
		Description: "Remove a repository from a project's spec sources, a bearer naming its session in the session " +
			"query parameter. Appends settings.spec_source.updated with deleted true. 204. A repository that is not " +
			"owner/name is 400 SOURCE_INPUT, one that is no source of the project 404 SOURCE_NOT_FOUND; 404 " +
			"PROJECT_NOT_FOUND for a project that does not exist. Needs the settings scope, as every write of a " +
			"setting does (403 OAUTH_SCOPE_REQUIRED otherwise). A bearer that proves no session and names none is 400 " +
			"ACTOR_KIND, one that names the session of another person or a Legion daemon's session 403 ACTOR_SESSION_MISMATCH.",
		Going:    goingapi.Declared{Row: "Stop taking approved specs from", Heading: "Stop taking approved specs from {owner}/{repo} for {key}", Words: goingSourceWords, Example: "stop taking the approved specs of WEB from acme/specs"},
		Handler:  (&Server{Server: s}).deleteSpecSourceV2,
		Resource: "spec-sources", Kind: core.KindItemForAPI, Key: "{owner}/{repo}",
		Shape: core.RouteShape{Status: http.StatusNoContent},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathProjectForAPI,
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, core.ProjectMissingRefusal, core.SourceInputRefusal, sourceMissingRefusal,
			core.BearerNamesNoSessionRefusal, core.ActingSessionMismatchRefusal,
		},
		RefusalForm: core.RefusalProblem,
	}
})
