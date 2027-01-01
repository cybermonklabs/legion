package access

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/people", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOpenOnlyForAPI,
		Read:  core.ReadNoHistory,
		Description: fmt.Sprintf("Everyone who has signed in, in the order of their lowercase emails, each {email, name}: the "+
			"assignee picker's options, and the directory of people. An administrator (DISPATCH_ADMINS) signed in as "+
			"themselves also reads each person's member_kind, and left_out names it for every other caller. A stored "+
			"name keeps at most %d Unicode code points after control characters and invisible format characters other "+
			"than the zero-width joiner and non-joiner are removed, and a later sign-in without a name keeps it for the "+
			"same account. A person's place never changes, so each one who stays comes exactly once. %s",
			peoplestore.MaxPersonNameRunes, core.TokenListText),
		Handler:  (&Server{Server: s}).listPeopleV2,
		Resource: "people", Kind: core.KindCollectionForAPI, Key: "{email}",
		Query:       routing.ListQuery{},
		List:        core.TokenListBounds,
		Shape:       core.RouteShape{Status: http.StatusOK, Response: peopleV2{}},
		Refusals:    core.TokenListRefusals(),
		RefusalForm: core.RefusalProblem,
	}
})
