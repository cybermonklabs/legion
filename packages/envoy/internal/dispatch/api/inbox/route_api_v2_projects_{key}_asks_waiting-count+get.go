package inbox

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/asks/waiting-count", Caller: routing.Caller{Kind: routing.CallerPerson},
		Sight: routing.SightPath,
		Read:  core.ReadNoHistory,
		Description: "The number of open asks of one project waiting on the caller (the person scope), by the rule " +
			"of /me/asks/waiting-count over the asks GET /api/v1/inbox?project={key} lists: an ask whose issue, or " +
			"whose project document, is the project's, whose turn is a person's, that the caller has not snoozed past " +
			"now, and whose person is the caller. {count}, and no ask row. The project page's Blocked on you reads it. " +
			"404 PROJECT_NOT_FOUND for a project that does not exist.",
		Handler:  (&Server{Server: s}).getProjectAsksWaitingCount,
		Resource: "waiting-count", Kind: routing.KindReport,
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: AsksWaitingCount{},
			TaggedAtV1: "The project page reads this count again on each ask event and on focus, and most reads find " +
				"it as it was: a read that names the tag of the count it holds is answered 304 with no body.",
		},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, core.ProjectMissingRefusal},
	}
})
