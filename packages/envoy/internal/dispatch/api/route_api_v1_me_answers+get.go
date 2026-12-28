package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/me/answers",
	Caller:  callerRule{Kind: callerPerson},
	Sight:   sightOpenOnly,
	Description: fmt.Sprintf("The caller's own answers and replies on asks across issues and project documents, newest first: each row is an answer (the ask.answered event's answer, and whether it is still the ask's current one) or a reply, with the ask's question, state, owner and deep link; pages with limit (1-%d, default %d) and offset; {rows, total, limit, offset}.",
		myAnswersMaxLimit, myAnswersDefaultLimit) +
		" A row is an answer with current, or a reply. Each row gives the ask's question, kind, state, owner, " +
		"and deep link. An answer row comes from an ask.answered event whose actor is the user named in " +
		fmt.Sprintf("the answer. Restoring an answered block does not add a row. limit is 1 to %d and defaults to %d. ",
			myAnswersMaxLimit, myAnswersDefaultLimit) +
		"offset is a non-negative integer. An invalid limit or offset returns 400 INVALID_QUERY." +
		" project is repeatable and matches any named project, standalone project documents included. root names " +
		"an issue and matches it and every issue below it, their documents included; a standalone project document " +
		"has no issue tree. through_token is yes for a recorded agent act, no for the person directly, and any other " +
		"value matches the token name recorded at the act. since and until are inclusive RFC 3339 bounds on the " +
		"recorded write's time; a malformed bound, or since after until, returns 400 INVALID_QUERY. The filters " +
		"combine before the total and the page are read. A row is listed and counted only while the caller's " +
		"credential sees the ask's project: a full member taken off a private project's list, or a token whose list " +
		"leaves that project out, reads no row of it. Issue rows also carry optional project and root keys, " +
		"root being the top of the chain of issues the caller sees above the issue, a parent it does not see " +
		"reading as none, even when the filter starts at an intermediate issue; root= descends through no issue " +
		"the caller does not see. " +
		"GET /api/v2/me/answers takes only limit and offset: its items are keyed by kind, carry no project or root, " +
		"and each answer carries the caller's agree mark on it.",
	Handler:   (*server).listMyAnswers,
	Successor: successorIs(http.MethodGet, "/me/answers"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:     routeShape{Status: http.StatusOK, Response: displaymodel.MyAnswersResponse{}, Params: myHistoryQuery{}},
})
