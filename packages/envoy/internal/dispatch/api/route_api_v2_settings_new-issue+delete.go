package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodDelete, Pattern: "/settings/new-issue", Caller: callerRule{Kind: callerSettings},
		Resource: "new-issue", Kind: kindSingleton,
		Sight:       sightOpenOnly,
		OwnerRules:  []store.OwnerRule{store.OwnerWritesNewIssueSettings},
		Description: "Remove the stored new-issue defaults and restore the deployment's environment defaults. A bearer whose credential proves no session names its acting session in actor. Needs the settings scope, as every write of a setting does (403 OAUTH_SCOPE_REQUIRED otherwise).",
		Handler:     s.deleteNewIssueSettings,
		GoingExempt: goingWriteNoToolYet,
		Body:        requestBody{Kind: bodyJSON, Type: actorInput{}, Optional: true},
		Shape:       routeShape{Status: http.StatusNoContent},
		Scope:       scopeDeployment,
	}
})
