package access

import (
	"fmt"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/peoplestore"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/users", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightOpenOnly,
		Read:  s.DeclaredRead("GET /api/v1/users"),
		Description: fmt.Sprintf("Everyone who has signed in, by lowercase email, each {login, name}: the assignee picker's "+
			"options, and the directory of people. name is null until a sign-in supplies a name claim. A stored name "+
			"keeps at most %d Unicode code points after control characters and invisible format characters other than "+
			"the zero-width joiner and non-joiner are removed, and a later sign-in without a name keeps it for the "+
			"same account. Every authenticated caller permitted to read the present reads the list: it belongs to no "+
			"project. limit 1 to 200 (default 50) and offset.", peoplestore.MaxPersonNameRunes),
		Handler:  (&Server{Server: s}).listUsersV2,
		Resource: "users", Kind: routing.KindCollection,
		Query:       usersV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[signedInUserV2]{}},
		Refusals:    core.ListRefusals(),
		RefusalForm: routing.RefusalProblem,
	}
})
