package conversations

import (
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Going: goingapi.Declared{Of: "/messages/{id}", Noun: "message", Label: "body", Content: []string{"body"}},

		Method: http.MethodGet, Pattern: "/issues/{key}/messages", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read:  s.DeclaredRead("GET /api/v1/issues/{key}/messages"),
		Description: "List an issue's message threads, oldest first: the root messages of the issue, a targeted one " +
			"listed like any other. It holds a post that was a message, a post to a recipient that came through a message route, and a person's comment on the issue that names one recipient alone, with a delivery; every other comment is on GET /api/v2/issues/{key}/comments alone. " + MessageThreadText + " limit 1 to 200 (default 50) and offset; {items, total, " +
			"limit, offset}. 404 ISSUE_NOT_FOUND for an issue that does not exist.",
		Handler:  (&Server{Server: s}).listIssueMessagesV2,
		Resource: "messages", Kind: routing.KindCollection, Key: "{id}",
		Query:    issueMessagesV2Query{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: core.Page[messageThreadV2]{}},
		Refusals: core.ListRefusals(documentkit.IssueMissingRefusal),
	}
})
