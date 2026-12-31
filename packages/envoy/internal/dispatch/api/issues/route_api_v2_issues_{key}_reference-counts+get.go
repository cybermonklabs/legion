package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/reference-counts", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read:  core.ReadNoHistory,
		Description: "How many rows two lists of GET /api/v2/issues/{key}/references hold for this reader, with no row: links, " +
			"the total of relation=links, and linked_from_only, the total of relation=linked_from_only. A node that the issue " +
			"links to and that links back counts in links alone, so the two counts share no node, and a node the caller may " +
			"not read counts in neither. The answer carries an ETag; If-None-Match answers 304. The statements of the reference " +
			"read share one 2 s budget, and a read that reaches it counts nothing and answers 503 REFERENCES_TIMEOUT, to be " +
			"asked again later. 404 ISSUE_NOT_FOUND.",
		Handler:  (&Server{Server: s}).getIssueReferenceCountsV2,
		Resource: "reference-counts", Kind: core.KindReportForAPI,
		Shape: core.RouteShape{Status: http.StatusOK, Response: issueReferenceCountsV2{}},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.IssueMissingRefusal,
			{Condition: apicode.ReferencesBudgetSpent, Code: apicode.ReferencesTimeout},
		},
		RefusalForm: core.RefusalProblem,
	}
})
