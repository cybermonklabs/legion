package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/tree", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read:  core.ReadNoHistory,
		Description: "Read an issue's visible tree. The root is the issue's node. branch names a visible node " +
			"and reads its children in tree order. Each page holds at most 50 children of a node, " +
			"and each node names its visible child_count and a children_cursor where more remain. " +
			"Send that cursor beside the same branch to read its next children. " +
			"The page's cursor and remaining describe its requested branch. kind=issue reads at most 20 " +
			"direct child issues with status, claim holder and direct-child counts. " +
			"Each child's plan_needs names the stored qualified needs of its selected plan whose issue the reader may see; " +
			"its needs stays its blocked_by links. " +
			"The first comment window contains the newest 200 visible root comments in tree order. " +
			"Use the response's comments_before to request the next older window. " +
			"To continue paging within that window, send its cursor and the same comments_before. " +
			"Do not send comments_before with branch. " +
			"Dispatch-Trees: 1 adds text_tree and attribute_trees for known prose attributes; " +
			"the serialized trees and continuation cursors count inside the 1,000,000-byte page limit. " +
			"view=plan lists tasks in dependency order using each task's issue and plan document, " +
			"and names cycles and issue start and done positions. A plan_needs tuple runs from a task, or its issue " +
			"where the Plan holds no row of the task, to each issue the reader may see that a stored qualified need " +
			"of the issue's selected plan names. It holds at most 50 rows per page " +
			"and cannot go with branch, kind or comments_before. " +
			"view=conversation lists the issue's exchange in pre-order, at most 200 nodes and 2,000,000 bytes a page, " +
			"where a node larger than that comes alone on its page: " +
			"its asks, the root comments and messages a person wrote in, and the constraints under the issue, " +
			"each followed by its replies and then the requirement and check nodes under it. " +
			"A root comment on a document's text stands there with its thread only while a requirement or check stands in it, " +
			"and each comment on a document's text carries on: the document's address, its slug and the words it quotes. " +
			"An answered ask carries its answer, a requirement or check its revision, and a check what it serves. " +
			"agent_threads counts the root threads only agents wrote, which it leaves out; may_write and may_settle " +
			"say whether the caller may write and settle the issue's nodes. Once a requirement or check of the issue " +
			"is made or moved, the cursor of an earlier page is refused: read the first page again. " +
			"It cannot go with branch, kind or comments_before. " +
			"An invisible node answers as missing.",
		Handler:  (&server{Server: s}).getIssueTreeV2,
		Resource: "issues", Kind: core.KindItemForAPI, Key: "{key}",
		Query: issueTreeQuery{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: displaymodel.IssueTreeRead{}},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.IssueMissingRefusal,
			{Condition: apicode.TreeQueryInvalid, Code: apicode.InvalidQuery},
			{Condition: apicode.TreeBranchMissing, Code: apicode.NotFound},
			{Condition: apicode.TreeNodeTooLargeForPage, Code: apicode.TreeNodeTooLarge},
			{Condition: apicode.ReferencedBlockIndexOwed, Code: apicode.BlockIndexOwed},
		},
	}
})
