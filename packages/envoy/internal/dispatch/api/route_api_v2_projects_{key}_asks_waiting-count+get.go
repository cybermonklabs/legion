package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	count := "The number of open asks of one project waiting on the caller (the person scope), by the rule " +
		"of /me/asks/waiting-count over the asks GET /api/v1/inbox?project={key} lists: an ask whose issue, or " +
		"whose project document, is the project's, whose turn is a person's, that the caller has not snoozed past " +
		"now, and whose person is the caller. {count}, and no ask row. The project page's Blocked on you reads it. "
	return routeRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/asks/waiting-count", Auth: authAny,
		Read:            readNoHistory,
		Description:     count + "404 PROJECT_NOT_FOUND for a project that does not exist or that the caller may not see.",
		DescriptionAtV1: count + "404 PROJECT_NOT_FOUND for a project that does not exist.",
		Handler:         s.getProjectAsksWaitingCount,
		Resource:        "waiting-count", Kind: kindReport,
		Shape: routeShape{
			Status: http.StatusOK, Response: asksWaitingCount{},
			TaggedAtV1: "The project page reads this count again on each ask event and on focus, and most reads find " +
				"it as it was: a read that names the tag of the count it holds is answered 304 with no body.",
		},
		OAuthScopes: routeScopeSet{model.ScopePerson},
		Refusals:    []apicode.Refusal{undeclaredKeyRefusal, projectMissingRefusal},
	}
})
