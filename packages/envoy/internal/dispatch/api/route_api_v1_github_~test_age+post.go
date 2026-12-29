//go:build testhooks

package api

import "net/http"

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/github/_test/age",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightDeployment,
	Description: "Test hook: change only the durable timestamp of GitHub visibility, proof, denial, token, pending_link or read_claim state. Times are relative to PostgreSQL now(). No matching record answers 404 NOTHING_TO_AGE.",
	Handler:     (*server).ageGitHubState,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusNoContent, Request: githubAgeInput{}},
})
