package conversations

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"net/http"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/comments", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read:  s.DeclaredRead("GET /api/v1/issues/{key}/comments"),
		Description: "List an issue's comments, oldest first: its own, those anchored in its documents, the replies and " +
			"the ask threads' comments. " +
			"artifact=<document id> keeps the comments anchored in one document of the issue, which are its root comments " +
			"and suggestions, since a reply carries no anchor. limit 1 to 200 (default 50) and offset; {items, total, " +
			"limit, offset}. The answer carries an ETag, which moves for every write the list shows, a delivery attempt " +
			"that appends no event included, and for every page; If-None-Match answers 304. A comment's author carries " +
			"proven: true when the write's credential proved it (a browser's person, a broker-issued token's session), and " +
			"no proven when the request only named it. 404 ISSUE_NOT_FOUND for an issue that does not exist.",
		Handler:  (&Server{Server: s}).listIssueCommentsV2,
		Going:    goingapi.Declared{Of: "/comments/{id}", Noun: "comment", Label: "body"},
		Resource: "comments", Kind: core.KindCollectionForAPI, Key: "{id}",
		Query:    issueCommentsV2Query{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: core.Page[displaymodel.ShapedComment]{}},
		Refusals: core.ListRefusals(documentkit.IssueMissingRefusal),
	}
})
