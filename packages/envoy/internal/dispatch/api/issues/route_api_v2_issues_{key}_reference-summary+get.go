package issues

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/reference-summary", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read:  core.ReadNoHistory,
		Description: "The links GET /api/v2/issues/{key}/references lists, both ways, with the mentions cut: {links, linked_from}, " +
			"each {deliberate, mentions}. deliberate is every node that a link of a kind other than mentions joins to the issue " +
			"or to its own content, in either direction, in the order of the node's kind, then its id. mentions is a page of the " +
			"other nodes, {items, total, limit, offset}: the 50 with the newest link in either direction, newest first, then by the node's kind and " +
			"id, and the count of all. GET /api/v2/issues/{key}/references?relation=mentions_out, or mentions_in, answers the " +
			"rest in that order. Each row is {node, name, kinds, via}, as that route answers it. A node that links to the issue " +
			"and is linked from it is a row of links alone, with also_references true. " +
			"A caller that sent Dispatch-Trees: 1 is also given name_tree on each row. " +
			"The answer is read in one snapshot, by what the caller may read in it. A node the caller may not read is no row and counts in no total. A row that cannot be loaded fails the answer " +
			"that holds it and is counted in every other. The answer carries an ETag; If-None-Match answers 304. The " +
			"statements share the 2 s budget of the references read: 503 REFERENCES_TIMEOUT. 404 ISSUE_NOT_FOUND.",
		Handler:  (&Server{Server: s}).getIssueReferenceSummaryV2,
		Resource: "reference-summary", Kind: core.KindReportForAPI,
		Shape: core.RouteShape{Status: http.StatusOK, Response: referenceSummaryV2{}},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, {Condition: apicode.ReferencesBudgetSpent, Code: apicode.ReferencesTimeout},
		},
		RefusalForm: core.RefusalProblem,
	}
})
