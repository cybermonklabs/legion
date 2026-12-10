package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/tree", Auth: authAny, Versions: onlyV2,
		Read: declaredRead("GET /api/v1/issues/{key}/tree"),
		Description: fmt.Sprintf("One issue's canonical tree as the caller may see it: "+
			"{issue, converted, documents, view, counts, nodes, document_nodes, tuples, cursor, remaining, comments_before}. "+
			"Without view or kind, preserves the retained skeleton without loading view candidates. "+
			"view=conversation and view=graph are fixed scopes over the same builder, preorder, canonical parents and bounded pager (up to %[1]d comments, %[2]d nodes and %[3]d bytes per page); "+
			"view=spec, view=verification and view=decisions keep their filter memberships, and plan is not served. "+
			"Repeated kind selects a deduplicated sorted OR-filter with visible ancestors as context. "+
			"frame (boolean, accepting 1/0 and true/false) asks a filter view for visible main-kind filter counts on every page of the first comment page and memo: true on the requested issue's opening memo on the first page; both scopes always include them, and frame without view or beside kind is 400 INVALID_QUERY. "+
			"Descendant issue rows carry author: [] and lifecycle status; visible descendants below hidden intermediates stand under their nearest visible ancestor. "+
			"Undeclared query keys answer 400 QUERY_KEY_UNKNOWN; missing issues answer 404 ISSUE_NOT_FOUND; oversized single nodes answer 413 TREE_NODE_TOO_LARGE or 413 TREE_NODE_CONTEXT_TOO_LARGE with a continuing cursor.",
			contracts.TreeCommentPageSize, contracts.TreePageMaxNodes, contracts.TreePageMaxBytes),
		Handler: s.getIssueTreeV2, Resource: "tree", Kind: kindReport, TreePaging: true,
		Query: issueTreeV2Query{},
		Shape: routeShape{
			Status: http.StatusOK, Response: model.IssueTreeRead{},
			Refusals: []routeAnswer{
				{Status: http.StatusRequestEntityTooLarge, Body: issueTreeNodeTooLarge{}},
				{Status: http.StatusRequestEntityTooLarge, Body: issueTreeNodeContextTooLarge{}},
			},
		},
		Refusals: documentRefusals(
			undeclaredKeyRefusal,
			issueMissingRefusal,
			apicode.Refusal{Condition: apicode.TreeNodeOverByteBound, Code: apicode.TreeNodeTooLarge},
			apicode.Refusal{Condition: apicode.TreeNodeOverNodeBound, Code: apicode.TreeNodeContextTooLarge},
		),
	}
})
