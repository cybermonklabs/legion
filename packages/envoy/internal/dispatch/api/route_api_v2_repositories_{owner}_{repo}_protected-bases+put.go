package api

import (
	"net/http"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/repositories/{owner}/{repo}/protected-bases", Auth: authAny, Sight: sightUntilPrivate, Versions: onlyV2,
		Description: "Set the explicit protected branches of a configured repository. Its GitHub default, when known, stays protected. This repository request uses zero run and mode epochs, zero expected revision and a null authority epoch. Resend the same body under the same request_id to recover its first answer.",
		Handler:     s.putProtectedBases, Body: requestBody{Kind: bodyJSON, Type: engineevent.EngineProtectedBasesRequest{}},
		Shape:    routeShape{Status: http.StatusOK, Response: protectedBasesResponse{}},
		Resource: "protected-bases", Kind: kindSingleton,
		OAuthScopes: v2PersonScope,
		Scope:       scopeProjectInBody, // The handler checks repository configuration against the caller's project.
		Refusals:    []apicode.Refusal{undeclaredKeyRefusal, projectMissingRefusal, projectInputRefusal},
	}
})
