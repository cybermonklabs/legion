//go:build testhooks

package github

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	wire "github.com/sjawhar/envoy/dispatchwire/github"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type (
	// AgeStateInput is the input of AgeState.
	AgeStateInput = routing.In[nothing, wire.GithubAgeInput]
	// AgeStateOutput is an answer with no body.
	AgeStateOutput struct{}
)

// AgeState is the test hook that moves durable GitHub state in time.
var AgeState = routing.Declare(Operations, routing.Operation[AgeStateInput, AgeStateOutput]{
	Huma: huma.Operation{Method: http.MethodPost, Path: "/github/_test/age", Description: "Test hook: change only the durable timestamp of GitHub visibility, proof, denial, token, pending_link or read_claim state; read_claim ends the lease of every read of GitHub. Times are relative to PostgreSQL now(). No matching record answers 404 NOTHING_TO_AGE."},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightDeployment, Scope: routing.ScopeDeployment, TestHook: true,
	},
	Body:    routing.RequestBody{Kind: routing.BodyJSON, Type: wire.GithubAgeInput{}},
	Answers: routing.AnswerSet{Status: http.StatusNoContent},
})
