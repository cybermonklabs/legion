package api

import "net/http"

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/people",
	Auth:        authAny,
	Description: "List signed-in people by email and name. Name is null until a sign-in supplies it.",
	Handler:     (*server).listPeople,
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: []directoryPerson{}},
})
