package github

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	wire "github.com/sjawhar/envoy/dispatchwire/github"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type (
	ReadAuthorityInput  = routing.In[wire.GithubAuthorityQuery, nothing]
	ReadAuthorityOutput struct {
		Body wire.GithubAuthorityAnswer
	}
)

var ReadAuthority = routing.Declare(Operations, routing.Operation[ReadAuthorityInput, ReadAuthorityOutput]{
	Huma: huma.Operation{Method: http.MethodGet, Path: "/github/_test/authority", Description: "Test hook: read durable GitHub authority without changing it. Visibility and proof answer validated_at_ms as epoch milliseconds. Generation answers a decimal string, or zero before any invalidation. Missing visibility or proof answers 404 NOT_FOUND."},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightDeployment, Read: readNoHistory, TestHook: true,
	},
	Query:   wire.GithubAuthorityQuery{},
	Answers: routing.AnswerSet{Status: http.StatusOK, Response: wire.GithubAuthorityAnswer{}, NoETag: "The hook reads current durable state on every call."},
})
