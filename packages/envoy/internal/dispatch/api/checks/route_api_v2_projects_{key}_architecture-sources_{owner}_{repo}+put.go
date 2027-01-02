package checks

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Going: goingapi.Declared{Row: "Add an architecture source to", Heading: "Add {owner}/{repo} as an architecture source of {key}", Words: goingSourceWords, Example: "add acme/payments as an architecture source of WEB"},

		Method: http.MethodPut, Pattern: "/projects/{key}/architecture-sources/{owner}/{repo}", Caller: routing.Caller{Kind: routing.CallerSettingsOrController}, Versions: routing.OnlyV2,
		Sight: routing.SightProjectSettings,
		Description: "Add a repository as an architecture source of a project, or change the branch of the source it " +
			"is, a bearer naming its session in actor, after proving the GitHub App can read it and that branch " +
			"is the name of a branch it has; a missing branch, a commit SHA, a relative ref (main~1, HEAD) or a refs/ path " +
			"is 409 SOURCE_ACCESS naming the value and the repository, as a credential problem is, and nothing is " +
			"written. 502 GITHUB_UNREADABLE when GitHub does not answer that check, fails it or limits its rate, with " +
			"Retry-After where a rate limit says how long, and nothing is written. " +
			"A blank branch and a repository that is not owner/name are 400 SOURCE_INPUT. A save resets the " +
			"source's sync bookkeeping, keeps its components and appends settings.architecture_source.updated. A source " +
			"records no setter, so an allowed save of the branch an enabled source already has answers the source " +
			"as it stands and writes nothing, the access check and the reset included. Answers 200 the source: " +
			architectureSourceText + ". Needs the settings scope, as every write of a setting does (403 " +
			"OAUTH_SCOPE_REQUIRED otherwise). 404 PROJECT_NOT_FOUND for a project that does not exist.",
		Handler:  (&Server{Server: s}).putArchitectureSourceV2,
		Resource: "architecture-sources", Kind: routing.KindItem, Key: "{owner}/{repo}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: putArchitectureSourceInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: model.ArchitectureSource{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathProject,
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, core.ProjectMissingRefusal, core.SourceInputRefusal, sourceUnreadableRefusal, core.GitHubReadFailedRefusal},
	}
})
