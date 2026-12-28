package api

import "net/http"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/settings/direct-post-form", Caller: callerRule{Kind: callerSignedIn},
		Sight: sightDeployment,
		Read:  readNoHistory,
		Description: "The form in which Dispatch sends an agent session a direct post, a broadcast's copy and a definition's question: " +
			"message, which every plugin reads, or comment, the form in which Dispatch stores them. " +
			"With who last changed it and when, both null until somebody has. A deployment with no stored form answers comment.",
		Handler: s.getDirectPostForm,
		Shape:   routeShape{Status: http.StatusOK, Response: directPostFormSettings{}},
	}
})
