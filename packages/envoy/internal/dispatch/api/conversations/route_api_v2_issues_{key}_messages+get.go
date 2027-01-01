package conversations

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/messages", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read:  core.AnswersAtACut(s.DeclaredRead("GET /api/v1/issues/{key}/messages"), asOfIssueMessagesV2AtACut),
		Description: "List an issue's message threads, oldest first: the root messages of the issue, a targeted one " +
			"listed like any other. " + MessageThreadText + " limit 1 to 200 (default 50) and offset; {items, total, " +
			"limit, offset}. 404 ISSUE_NOT_FOUND for an issue that does not exist.",
		Handler:  (&Server{Server: s}).listIssueMessagesV2,
		Resource: "messages", Kind: core.KindCollectionForAPI, Key: "{id}",
		Query:        issueMessagesV2Query{},
		Shape:        core.RouteShape{Status: http.StatusOK, Response: core.Page[messageThreadV2]{}},
		AbsentFields: slices.Concat(messageFieldsV2("/items/*"), messageFieldsV2("/items/*/replies/*")),
		Refusals:     core.ListRefusals(documentkit.IssueMissingRefusal),
	}
})
