package access

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/people",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightUntilPrivate,
	Description: fmt.Sprintf("List signed-in people as [{name, email}], sorted by email. Any authenticated "+
		"credential permitted to read the present can use this directory. Name is null until a sign-in "+
		"supplies a name claim. A stored name keeps at most %d Unicode code points (peoplestore.MaxPersonNameRunes) "+
		"after control characters and invisible format characters other than the zero-width joiner and "+
		"non-joiner are removed. A later sign-in without a name keeps the stored name for the same account.",
		peoplestore.MaxPersonNameRunes),
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).listPeople(arg0, arg1)
	},
	Read:  routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape: core.RouteShape{Status: http.StatusOK, Response: []core.DirectoryPerson{}},
})
