package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/users",
	Auth:    authAny,
	Sight:   sightFiltered,
	Description: "Everyone who has signed in, by lowercase email: the assignee picker's options. Every authenticated caller reads it: it belongs to no project. A restricted member reads only its own login and those of the people of its projects." +
		" The response is {users: [{login}]}, sorted by lowercase email. It supplies the assignee picker's " +
		"options.",
	Handler:   (*server).listUsers,
	Successor: successorIs(http.MethodGet, "/users"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:     routeShape{Status: http.StatusOK, Response: listUsersResponse{}},
})
