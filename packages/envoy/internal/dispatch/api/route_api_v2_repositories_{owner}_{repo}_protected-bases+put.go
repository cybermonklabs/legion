package api

import (
	"net/http"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/repositories/{owner}/{repo}/protected-bases", Auth: authAny, Sight: sightUntilPrivate, Versions: onlyV2,
		Description: "Set the explicit protected branches of a repository. The caller must see every project that configures it, including through an issue. Restricted members cannot write. Its GitHub default, when known, stays protected. This repository request uses zero run and mode epochs, zero expected revision and a null authority epoch. Resend the same request ID, repository and body to recover the first answer. The same caller's reuse for another request is 409 with reason request_id_reused.",
		Handler:     s.putProtectedBases, Body: requestBody{Kind: bodyJSON, Type: engineevent.EngineProtectedBasesRequest{}},
		Shape: routeShape{
			Status: http.StatusOK, Response: protectedBasesResponse{},
			Refusals: []routeAnswer{
				{Status: http.StatusConflict, Body: engineevent.EngineHTTPAnswer{}},
				{Status: http.StatusForbidden, Body: engineevent.EngineHTTPAnswer{}},
			},
		},
		Resource: "protected-bases", Kind: kindSingleton,
		OAuthScopes: v2PersonScope,
		Scope:       scopeProjectInBody,
		Refusals:    []apicode.Refusal{undeclaredKeyRefusal, projectMissingRefusal, projectInputRefusal},
	}
})
