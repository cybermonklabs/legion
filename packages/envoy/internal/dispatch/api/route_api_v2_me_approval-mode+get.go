package api

import "net/http"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/me/approval-mode", Caller: callerRule{Kind: callerPersonalCredential}, Versions: onlyV2,
		Sight: sightOwn,
		Description: "Read the caller's approval mode for new command-bar conversations: ask, where every plan waits for " +
			"the person, or auto_review, where a separate typed judgment lets through the changes of fields, links and " +
			"claims, and the creates with a title and no text, that the person's words ask for. ask where the caller saved none.",
		Handler:  s.getGoingApprovalMode,
		Resource: "approval-mode", Kind: kindSingleton,
		Shape: routeShape{Status: http.StatusOK, Response: goingApprovalMode{}},
		Read:  readNoHistory,
	}
})
