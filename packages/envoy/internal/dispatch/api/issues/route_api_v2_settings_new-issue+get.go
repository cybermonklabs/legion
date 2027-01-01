package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/settings/new-issue", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight:      routing.SightFiltered,
		OwnerRules: []ownerrule.Rule{store.OwnerReadsNewIssueSettings},
		Read:       s.DeclaredRead("GET /api/v1/settings/new-issue"),
		Description: "What the dashboard's search bar files a person's unmatched typed words as: " +
			"the label and session set by PUT /api/v2/settings/new-issue. Until a pair is stored, " +
			"DISPATCH_NEW_ISSUE_LABEL and DISPATCH_NEW_ISSUE_SESSION supply the values; unset fields are empty, " +
			"and so is the session for a caller who may not see it and for a limited member whose messages do not reach it. " +
			"Each upgraded process reads the stored pair, which survives a restart. An older server reads only its environment; " +
			"wait until all processes are upgraded before writing the pair. Rolling back to an older server reads its environment " +
			"but leaves the stored pair for a later upgrade.",
		Handler:  (&Server{Server: s}).GetNewIssueSettings,
		Resource: "new-issue", Kind: routing.KindSingleton,
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.NewIssueSettings{}},
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal},
		RefusalForm: routing.RefusalProblem,
	}
})
