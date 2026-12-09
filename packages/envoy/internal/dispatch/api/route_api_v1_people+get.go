package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/people",
	Auth:    authAny,
	Description: fmt.Sprintf("List signed-in people by email and name. Name is null until a sign-in "+
		"supplies it. A stored name keeps at most %d Unicode code points after control characters "+
		"and invisible format characters other than the zero-width joiner and non-joiner are "+
		"removed.", peoplestore.MaxPersonNameRunes),
	Handler: (*server).listPeople,
	Read:    readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:   routeShape{Status: http.StatusOK, Response: []directoryPerson{}},
})
