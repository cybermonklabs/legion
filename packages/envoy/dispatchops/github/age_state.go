package github

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	wire "github.com/sjawhar/envoy/dispatchwire/github"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type (
	AgeStateInput  = routing.In[nothing, wire.GithubAgeInput]
	AgeStateOutput struct{}
)

var AgeState = routing.Declare(Operations, routing.Operation[AgeStateInput, AgeStateOutput]{
	Huma: huma.Operation{Method: http.MethodPost, Path: "/github/_test/age", Description: "Test hook: change only the durable timestamp of GitHub visibility, proof, denial, token, pending_link or read_claim state. Times are relative to PostgreSQL now(). No matching record answers 404 NOTHING_TO_AGE."},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightDeployment, Scope: routing.ScopeDeployment, TestHook: true,
	},
	Body:    routing.RequestBody{Kind: routing.BodyJSON, Type: wire.GithubAgeInput{}},
	Answers: routing.AnswerSet{Status: http.StatusNoContent},
})
