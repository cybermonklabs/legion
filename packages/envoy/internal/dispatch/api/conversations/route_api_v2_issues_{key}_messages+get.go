package conversations

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/messages", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read:  core.AnswersAtACut(s.DeclaredRead("GET /api/v1/issues/{key}/messages"), asOfIssueMessagesV2AtACut),
		Description: "List an issue's message threads, oldest first: the root messages of the issue, a targeted one " +
			"listed like any other. It holds a post that was a message, a post to a recipient that came through a message route, and a person's comment on the issue that names one recipient alone, with a delivery; every other comment is on GET /api/v2/issues/{key}/comments alone. " + MessageThreadText + " limit 1 to 200 (default 50) and offset; {items, total, " +
			"limit, offset}. 404 ISSUE_NOT_FOUND for an issue that does not exist.",
		Handler:  (&Server{Server: s}).listIssueMessagesV2,
		Resource: "messages", Kind: routing.KindCollection, Key: "{id}",
		Query:        issueMessagesV2Query{},
		Shape:        core.RouteShape{Status: http.StatusOK, Response: core.Page[messageThreadV2]{}},
		AbsentFields: slices.Concat(messageFieldsV2("/items/*"), messageFieldsV2("/items/*/replies/*")),
		Refusals:     core.ListRefusals(documentkit.IssueMissingRefusal),
	}
})
