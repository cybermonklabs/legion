package api

import "net/http"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodDelete, Pattern: "/settings/new-issue", Auth: authAny,
		Resource: "new-issue", Kind: kindSingleton,
		Description: "Remove the stored new-issue defaults and restore the deployment's environment defaults. A bearer whose credential proves no session names its acting session in actor.",
		Handler:     s.deleteNewIssueSettings,
		Body:        requestBody{Kind: bodyJSON, Type: actorInput{}, Optional: true},
		Shape:       routeShape{Status: http.StatusNoContent},
		Scope:       scopeDeployment,
	}
})
