package api

import "net/http"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/me/push", Caller: callerRule{Kind: callerBrowserSignIn},
		Sight:       sightDeployment,
		Description: "Read the public key for this deployment's push notifications, as a base64url uncompressed P-256 point, or null when push is off.",
		Handler:     s.getPush,
		Resource:    "push", Kind: kindSingleton,
		Shape:       routeShape{Status: http.StatusOK, Response: pushPublicKeyAnswer{}},
		Read:        readNoHistory,
		RefusalForm: RefusalProblem,
	}
})
