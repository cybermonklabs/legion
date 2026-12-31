package inbox

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/me/marks/{kind}/{id}", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight: routing.SightUntilPrivate,
		Read:  core.ReadNoHistory,
		Description: "The caller's mark of one kind on one object, its target's default state where the caller has " +
			"written none. " + markText + ". Needs the person " +
			"scope. The target must exist: 404 ISSUE_NOT_FOUND, ARTIFACT_NOT_FOUND, THREAD_NOT_FOUND (an id that is no " +
			"ask, root comment or root message), MESSAGE_NOT_FOUND or ASK_NOT_FOUND by kind; an agent mark's session " +
			"is not held to exist.",
		Handler:  (&Server{Server: s}).getMarkV2,
		Resource: "marks", Kind: routing.KindItem, Key: "{kind}/{id}",
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.MarkV2{}},
		IDs:         v2MarkIDs(),
		Refusals:    markTargetRefusals(),
		RefusalForm: routing.RefusalProblem,
	}
})
