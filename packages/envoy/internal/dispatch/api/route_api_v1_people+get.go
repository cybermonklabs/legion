package api

import (
	"fmt"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/peoplestore"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/people",
	Caller:  callerRule{Kind: callerSignedIn},
	Sight:   sightUntilPrivate,
	Description: fmt.Sprintf("List signed-in people as [{name, email}], sorted by email. Any authenticated "+
		"credential permitted to read the present can use this directory. Name is null until a sign-in "+
		"supplies a name claim. A stored name keeps at most %d Unicode code points (peoplestore.MaxPersonNameRunes) "+
		"after control characters and invisible format characters other than the zero-width joiner and "+
		"non-joiner are removed. A later sign-in without a name keeps the stored name for the same account.",
		peoplestore.MaxPersonNameRunes),
	Handler: (*server).listPeople,
	Read:    readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:   routeShape{Status: http.StatusOK, Response: []directoryPerson{}},
})
