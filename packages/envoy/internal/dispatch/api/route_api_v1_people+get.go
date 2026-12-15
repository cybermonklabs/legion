package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/people",
	Auth:    authAny,
	Sight:   sightFiltered,
	Description: fmt.Sprintf("List signed-in people as [{name, email}], sorted by email. Any authenticated "+
		"credential permitted to read the present can use this directory. A restricted member lists only itself and the people of its projects. Name is null until a sign-in "+
		"supplies a name claim. A stored name keeps at most %d Unicode code points (store.MaxPersonNameRunes) "+
		"after control characters and invisible format characters other than the zero-width joiner and "+
		"non-joiner are removed. A later sign-in without a name keeps the stored name for the same account.",
		store.MaxPersonNameRunes),
	Handler: (*server).listPeople,
	Read:    readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:   routeShape{Status: http.StatusOK, Response: []directoryPerson{}},
})
