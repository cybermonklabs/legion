package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/tree", Auth: authAny, Versions: onlyV2,
		Sight: sightPath,
		Read:  readNoHistory,
		Description: "Read an issue's visible tree. The root is the issue's node. branch names a visible node " +
			"and reads its children in tree order. Each page holds at most 50 children of a node, " +
			"and each node names its visible child_count and a children_cursor where more remain. " +
			"Send that cursor beside the same branch to read its next children. " +
			"The page's cursor and remaining describe its requested branch. kind=issue reads at most 20 " +
			"direct child issues with status, claim holder and direct-child counts. " +
			"The first comment window contains the newest 200 visible root comments in tree order. " +
			"Use the response's comments_before to request the next older window. " +
			"To continue paging within that window, send its cursor and the same comments_before. " +
			"Do not send comments_before with branch. " +
			"Dispatch-Trees: 1 adds text_tree and attribute_trees for known prose attributes; " +
			"the serialized trees and continuation cursors count inside the 1,000,000-byte page limit. " +
			"A deferred document index answers BLOCK_INDEX_OWED until its authored order is available. " +
			"view=plan lists tasks in dependency order using each task's issue and plan document, " +
			"and names cycles and issue start and done positions. It holds at most 50 rows per page " +
			"and cannot go with branch, kind or comments_before. " +
			"An invisible node answers as missing.",
		Handler:  s.getIssueTreeV2,
		Resource: "issues", Kind: kindItem, Key: "{key}",
		Query: issueTreeQuery{},
		Shape: routeShape{Status: http.StatusOK, Response: displaymodel.IssueTreeRead{}},
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, issueMissingRefusal,
			{Condition: apicode.TreeQueryInvalid, Code: apicode.InvalidQuery},
			{Condition: apicode.TreeBranchMissing, Code: apicode.NotFound},
			{Condition: apicode.TreeNodeTooLargeForPage, Code: apicode.TreeNodeTooLarge},
			{Condition: apicode.ReferencedBlockIndexOwed, Code: apicode.BlockIndexOwed},
		},
	}
})
