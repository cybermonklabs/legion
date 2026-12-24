package api

import (
	"net/http"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/repositories/{owner}/{repo}/protected-bases", Auth: authAny, Versions: onlyV2,
		Sight: sightUntilPrivate, Scope: scopeProjectInBody, OAuthScopes: v2PersonScope,
		Description: "Set the protected bases of a repository, the branches a merge into which delivers an issue's " +
			"work: the whole list replaces the stored one. Only a person who is a full member of a project whose " +
			"repository this is may set it. Answers 200 with the stored list.",
		Handler: s.putProtectedBases, Resource: "protected-bases", Kind: kindSingleton,
		Body:     requestBody{Kind: bodyJSON, Type: engineevent.EngineProtectedBasesRequest{}, Schema: engineBodySchema("EngineProtectedBasesRequest")},
		Shape:    routeShape{Status: http.StatusOK, Response: protectedBasesAnswer{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal},
	}
})
