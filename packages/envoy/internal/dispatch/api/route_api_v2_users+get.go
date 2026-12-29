package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/users", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		RefusalForm: RefusalProblem,
		Sight:       sightUntilPrivate,
		Read:        s.declaredRead("GET /api/v1/users"),
		Description: "Everyone who has signed in, by lowercase email, each login: the assignee picker's options. " +
			"Every authenticated caller reads it: it belongs to no project. limit 1 to 200 (default 50) and offset.",
		Handler:  s.listUsersV2,
		Resource: "users", Kind: kindCollection,
		Query:    usersV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: page[dispatchUser]{}},
		Refusals: listRefusals(),
	}
})
