package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodDelete, Pattern: "/settings/new-issue", Auth: authAny,
		Resource: "new-issue", Kind: kindSingleton,
		Sight:       sightOpenOnly,
		Description: "Remove the stored new-issue defaults and restore the deployment's environment defaults. A bearer whose credential proves no session names its acting session in actor. Needs the settings scope, as every write of a setting does (403 OAUTH_SCOPE_REQUIRED otherwise).",
		Handler:     s.deleteNewIssueSettings,
		Body:        requestBody{Kind: bodyJSON, Type: actorInput{}, Optional: true},
		Shape:       routeShape{Status: http.StatusNoContent},
		Scope:       scopeDeployment,
		OAuthScopes: settingsScope,
		LoneCRs:     loneCRV2BodyActorRule(func(in actorInput) *model.Actor { return in.Actor }),
	}
})
