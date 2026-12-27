package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/users",
	Auth:    authAny,
<<<<<<< 05a4f6ee
	Sight:   sightOpenOnly,
||||||| d853902591c6066fe414bd7f2036c97f2a665487
=======
	Sight:   sightUntilPrivate,
>>>>>>> origin/legion/i19-e812
	Description: "Everyone who has signed in, by lowercase email: the assignee picker's options. Every authenticated caller reads it: it belongs to no project." +
		" The response is {users: [{login}]}, sorted by lowercase email. It supplies the assignee picker's " +
		"options.",
	Handler:   (*server).listUsers,
	Successor: successorIs(http.MethodGet, "/users"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:     routeShape{Status: http.StatusOK, Response: listUsersResponse{}},
})
