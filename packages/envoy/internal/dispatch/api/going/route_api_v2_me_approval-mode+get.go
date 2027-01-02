package going

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/me/approval-mode", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOwnForAPI, OnRequestPool: true,
		Description: "Read the caller's approval mode for new command-bar conversations: ask, where every plan waits for " +
			"the person, or auto_review, where a separate typed judgment lets through the changes of fields, links and " +
			"claims, and the creates with a title and no text, that the person's words ask for. ask where the caller saved none.",
		Handler:  (&Server{Server: s}).getGoingApprovalMode,
		Resource: "approval-mode", Kind: core.KindSingletonForAPI,
		Shape: core.RouteShape{Status: http.StatusOK, Response: goingApprovalMode{}},
		Read:  core.ReadNoHistory,
		Going: goingapi.Declared{LeftOut: "it is the command bar's own route: it reads the person's approval mode, which decides what the command bar may do without them"},
	}
})
