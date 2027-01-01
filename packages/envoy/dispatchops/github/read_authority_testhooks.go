//go:build testhooks

package github

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	wire "github.com/sjawhar/envoy/dispatchwire/github"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// AuthorityQuery names the durable authority to read.
type AuthorityQuery struct {
	Kind         string `query:"kind" enum:"visibility,proof,generation"`
	Repository   string `query:"repository"`
	GitHubUserID string `query:"github_user_id"`
}

type (
	// ReadAuthorityInput is the input of ReadAuthority.
	ReadAuthorityInput = routing.In[AuthorityQuery, nothing]
	// ReadAuthorityOutput is the durable authority read.
	ReadAuthorityOutput struct {
		Body wire.GithubAuthorityAnswer
	}
)

// ReadAuthority is the test hook that reads durable GitHub authority.
var ReadAuthority = routing.Declare(Operations, routing.Operation[ReadAuthorityInput, ReadAuthorityOutput]{
	Huma: huma.Operation{Method: http.MethodGet, Path: "/github/_test/authority", Description: "Test hook: read durable GitHub authority without changing it. Visibility and proof answer validated_at_ms as epoch milliseconds. Generation answers a decimal string, or zero before any invalidation. Missing visibility or proof answers 404 NOT_FOUND."},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightDeployment, Read: readNoHistory, TestHook: true,
	},
	Query:   AuthorityQuery{},
	Answers: routing.AnswerSet{Status: http.StatusOK, Response: wire.GithubAuthorityAnswer{}, NoETag: "The hook reads current durable state on every call."},
})
