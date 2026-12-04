package api

import "net/http"

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/people",
	Auth:        authAny,
	Description: "List signed-in people by email and name. Name is null until a sign-in supplies it. Names retain at most 256 Unicode code points after control and bidirectional-control characters are removed.",
	Handler:     (*server).listPeople,
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: []directoryPerson{}},
})
