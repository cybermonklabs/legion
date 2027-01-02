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
		Method: http.MethodGet, Pattern: "/issues/{key}/messages", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read:  s.DeclaredRead("GET /api/v1/issues/{key}/messages"),
		Description: "List an issue's message threads, oldest first: the root messages of the issue, a targeted one " +
			"listed like any other. " + MessageThreadText + " limit 1 to 200 (default 50) and offset; {items, total, " +
			"limit, offset}. 404 ISSUE_NOT_FOUND for an issue that does not exist.",
		Handler:  (&Server{Server: s}).listIssueMessagesV2,
		Resource: "messages", Kind: routing.KindCollection, Key: "{id}",
		Going:    goingapi.Declared{Of: "/messages/{id}", Noun: "message", Label: "body", Content: []string{"body"}},
		Query:    issueMessagesV2Query{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: core.Page[messageThreadV2]{}},
		Refusals: core.ListRefusals(documentkit.IssueMissingRefusal),
	}
})
