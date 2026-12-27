package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/users", Auth: authAny, Versions: onlyV2,
<<<<<<< 05a4f6ee
		Sight: sightOpenOnly,
||||||| d853902591c6066fe414bd7f2036c97f2a665487
		Sight: sightFiltered,
=======
		Sight: sightUntilPrivate,
>>>>>>> origin/legion/i19-e812
		Read:  declaredRead("GET /api/v1/users"),
		Description: "Everyone who has signed in, by lowercase email, each login: the assignee picker's options. " +
			"Every authenticated caller reads it: it belongs to no project. limit 1 to 200 (default 50) and offset.",
		Handler:  s.listUsersV2,
		Resource: "users", Kind: kindCollection,
		Query:    usersV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: page[dispatchUser]{}},
		Refusals: listRefusals(),
	}
})
