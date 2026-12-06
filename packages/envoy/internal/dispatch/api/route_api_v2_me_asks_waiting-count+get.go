package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/me/asks/waiting-count", Auth: authAny,
		Read: readNoHistory, // Reads the open asks the Inbox lists, their newest replies and the caller's snoozes.
		Description: "The number of open asks waiting on the caller (the person scope), by the rule the web app " +
			"applies to the rows of GET /api/v1/inbox (waitingOnYou): an ask the Inbox lists - open, on an open issue " +
			"or a project document - whose turn is a person's (waiting_on human), that the caller has not snoozed past " +
			"now (no snoozed_until, or one not after the server's clock), and whose person is the caller (the person it " +
			"was handed to, else its issue's assignee, else its project's default assignee). {count}, and no ask row. " +
			"The Inbox number adds the caller's credential requests that await a decision and their unread threads " +
			"(GET /api/v1/me/replies). A snooze that ends moves the count at the next read.",
		Handler:  s.getAsksWaitingCount,
		Resource: "waiting-count", Kind: kindReport,
		Shape: routeShape{
			Status: http.StatusOK, Response: asksWaitingCount{},
			TaggedAtV1: "Every page reads this count again on each ask event and on focus, and most reads find it as " +
				"it was: a read that names the tag of the count it holds is answered 304 with no body " +
				"(dispatch://INFRA-8052, R1 and R2).",
		},
		OAuthScopes: routeScopeSet{model.ScopePerson},
		Refusals:    []apicode.Refusal{undeclaredKeyRefusal},
	}
})
