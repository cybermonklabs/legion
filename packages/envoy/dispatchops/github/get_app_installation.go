package github

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	wire "github.com/sjawhar/envoy/dispatchwire/github"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type (
	AppInstallationInput  = routing.In[nothing, nothing]
	AppInstallationOutput struct {
		Body wire.AppInstallationResponse
	}
)

var GetAppInstallation = routing.Declare(Operations, routing.Operation[AppInstallationInput, AppInstallationOutput]{
	Huma: huma.Operation{Method: http.MethodGet, Path: "/repositories/{owner}/{repo}/app-installation", Description: "Whether Dispatch's GitHub App, which GitHub sends the repository's webhook events through, is " +
		"installed on the repository, read from GitHub on every call: installed, false when GitHub answers 404, " +
		"for a repository no mapping names too. 400 INVALID_REPOSITORY, before GitHub is asked anything, when " +
		"the path's owner or name has a character GitHub does not allow or the name is . or .. or empty or longer " +
		"than 100 characters (a trailing .git trimmed). 503 GITHUB_APP_UNCONFIGURED when Dispatch holds no App " +
		"key, 502 GITHUB_UNREADABLE naming the repository and GitHub's error on any other failure."},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightOpenOnly, Versions: routing.OnlyV2,
		Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory,
			WriteNote: "Writes nothing itself. When GitHub answers the installation lookup with a rate limit, the GitHub client records that limit in github_rate_limits on a context detached from the request (ratelimit.Record), as it does for every caller that reads GitHub: the row is GitHub's own state, not a fact of Dispatch's."},
		Resource: "app-installation", Kind: routing.KindSingleton,
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, repositoryPathInvalidRefusal, gitHubAppKeyMissingRefusal, gitHubReadFailedRefusal},
	},
	Answers: routing.AnswerSet{Status: http.StatusOK, Response: wire.AppInstallationResponse{}},
})
