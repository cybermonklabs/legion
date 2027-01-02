// Package repositories declares the calls about one repository that only Legion's own programs make.
package repositories

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire/github"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("repositories", routing.Policy{Versions: routing.OnlyInternal})

// Read reads from GitHub whether Dispatch's GitHub App is installed on a repository.
var Read = routing.Declare(Operations, routing.Operation[ReadInput, Answer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/repositories/{owner}/{repo}",
		Description: "Whether Dispatch's GitHub App, which GitHub sends the repository's webhook events through, is installed on the repository, read from GitHub on every call. " +
			"installed is false where GitHub answers 404, also for a repository that no mapping names. " +
			"400 INVALID_REPOSITORY comes before GitHub is asked: the owner or the name has a character that GitHub does not allow, is . or .., or is longer than 100 characters without a trailing .git. " +
			"503 GITHUB_APP_UNCONFIGURED is a Dispatch that holds no key of the App, and 502 GITHUB_UNREADABLE any other failure of the read.",
	},
	Policy: routing.Policy{
		Resource: "repositories", Kind: routing.KindSingleton,
		Internal: routing.InternalAddress{Programs: []routing.Program{routing.LegionDaemon}},
		Caller:   routing.Caller{Kind: routing.CallerSignedIn},
		Sight:    routing.SightOpenOnly,
		Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory,
			WriteNote: "Writes nothing itself. Where GitHub answers with a rate limit, the GitHub client records that limit in github_rate_limits, as it does for every caller that reads GitHub."},
		Refusals: []apicode.Refusal{
			{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown},
			{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
			{Condition: apicode.RepositoryPathInvalid, Code: apicode.InvalidRepository},
			{Condition: apicode.GitHubAppKeyMissing, Code: apicode.GitHubAppUnconfigured},
			{Condition: apicode.GitHubReadFailed, Code: apicode.GitHubUnreadable},
		},
	},
})

type ReadInput struct {
	routing.Chain
	Owner string `path:"owner"`
	Repo  string `path:"repo"`
}

type Answer struct {
	Body github.AppInstallationResponse
}
