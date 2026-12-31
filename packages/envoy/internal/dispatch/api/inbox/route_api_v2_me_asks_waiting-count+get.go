package inbox

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/me/asks/waiting-count", Caller: routing.Caller{Kind: routing.CallerPerson},
		Sight: routing.SightUntilPrivate,
		Read:  core.ReadNoHistory,
		Description: "The number of open asks waiting on the caller (the person scope), by the rule the web app " +
			"applies to the rows of GET /api/v1/inbox (waitingOnYou): an ask the Inbox lists - open, on an open issue " +
			"or a project document - whose turn is a person's (waiting_on human), that the caller has not snoozed past " +
			"now (no snoozed_until, or one not after the server's clock), and whose person is the caller (the person it " +
			"was handed to, else its issue's assignee, else its project's default assignee). {count}, and no ask row. " +
			"The Inbox number adds the caller's credential requests that await a decision and their unread threads " +
			"(GET /api/v1/me/replies). A snooze that ends moves the count at the next read.",
		Handler:  (&Server{Server: s}).getAsksWaitingCount,
		Resource: "waiting-count", Kind: routing.KindReport,
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: core.AsksWaitingCount{},
			TaggedAtV1: "Every page reads this count again on each ask event and on focus, and most reads find it as " +
				"it was: a read that names the tag of the count it holds is answered 304 with no body.",
		},
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal},
		RefusalForm: routing.RefusalProblem,
	}
})
