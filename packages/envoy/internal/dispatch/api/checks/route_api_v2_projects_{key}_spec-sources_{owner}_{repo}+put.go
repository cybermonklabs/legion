package checks

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Going: goingapi.Declared{Row: "Take approved specs from", Heading: "Take approved specs from {owner}/{repo} for {key}", Words: goingSourceWords, Example: "take the approved specs of WEB from acme/specs on the main branch"},

		Method: http.MethodPut, Pattern: "/projects/{key}/spec-sources/{owner}/{repo}", Caller: core.CallerRule{Kind: core.CallerSettingsOrControllerForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightProjectSettingsForAPI,
		Description: "Name a repository a spec source of a project, one whose approved spec of The Spec the project " +
			"holds, or change the branch of the source it is, a bearer naming its session in actor, after proving the " +
			"GitHub App can read it and that branch is the name of a branch it has; a missing branch, a commit SHA, a " +
			"relative ref (main~1, HEAD) or a refs/ path is 409 SOURCE_ACCESS naming the value and the repository, as a " +
			"credential problem is, and nothing is written. 502 GITHUB_UNREADABLE when GitHub does not answer that " +
			"check, fails it or limits its rate, with Retry-After where a rate limit says how long, and nothing is " +
			"written. A blank branch and a repository that is not owner/name are " +
			"400 SOURCE_INPUT. A source stays on until it is removed. A save appends settings.spec_source.updated. A " +
			"source records no setter, so an allowed save of the branch an enabled source already has answers the " +
			"source as it stands and writes nothing, the access check included. Answers 200 the source. Needs the " +
			"settings scope, as every write of a setting does (403 OAUTH_SCOPE_REQUIRED otherwise). 404 " +
			"PROJECT_NOT_FOUND for a project that does not exist.",
		Handler:  (&Server{Server: s}).putSpecSourceV2,
		Resource: "spec-sources", Kind: core.KindItemForAPI, Key: "{owner}/{repo}",
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: putSpecSourceInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: model.SpecSource{}},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathProjectForAPI,
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, core.ProjectMissingRefusal, core.SourceInputRefusal, sourceUnreadableRefusal, core.GitHubReadFailedRefusal},
	}
})
