package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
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
			"A node of a document carries document.position, which rises through the document: sort by it, but it has gaps and is no index. " +
			"The page's cursor and remaining describe its requested branch. kind=issue reads at most 20 " +
			"direct child issues with status, claim holder and direct-child counts. " +
			"Each child's plan_needs names the stored qualified needs of its selected plan whose issue the reader may see; " +
			"its needs stays its blocked_by links. " +
			"The first comment window contains the newest 200 visible root comments in tree order. " +
			"Use the response's comments_before to request the next older window. " +
			"To continue paging within that window, send its cursor and the same comments_before. " +
			"Do not send comments_before with branch. " +
			"Dispatch-Trees: 1 adds text_tree, attribute_trees for known prose attributes, " +
			"selected_trees for the labels an ask's answer chose, and reason_tree for the reason an ask was closed with; " +
			"the serialized trees and continuation cursors count inside the page limit, which is 1,000,000 bytes, and 2,000,000 with view=conversation. " +
			"view=plan lists tasks in dependency order using each task's issue and plan document, " +
			"and names cycles and issue start and done positions. A plan_needs tuple runs from a task, or its issue " +
			"where the Plan holds no row of the task, to each issue the reader may see that a stored qualified need " +
			"of the issue's selected plan names. It holds at most 50 rows per page " +
			"and cannot go with branch, kind or comments_before. " +
			"view=conversation lists the exchange that writes the issue's spec in pre-order, at most 200 nodes and 2,000,000 bytes a page, " +
			"where a node larger than that comes alone on its page. " +
			"Its roots are the constraints and the asks and comments written under the issue (under), " +
			"and each ask, root comment or root message with no under that a requirement or check stands under; " +
			"below each node stand its replies, the asks and comments written under it, and its requirement and check nodes. " +
			"include=criteria, which goes with view=conversation alone, also lists the issue's criteria (dispatch://criterion/<uuid>), " +
			"each under the ask or comment it was written under, with its author, made_at, text, state and revision, " +
			"and the requirements under it below it; a criterion counts as a requirement does where a root with no under is listed. " +
			"Without include=criteria no criterion is listed, and each node under one is listed in the criterion's place, " +
			"under the criterion's own parent, so an issue with no criterion reads the same with it and without it, " +
			"but for may_write_criteria, which only a read with include=criteria answers: whether the reader may write the " +
			"issue and the issue takes criterion writes, which an issue with no parent issue does; a client offers a criterion write only where it is true. " +
			"A criterion whose ask or comment the reader may not see is not listed, with include=criteria or without it, " +
			"and neither is a node that stands under it. " +
			"Where the issue holds a criterion, a cursor of a page read with include=criteria is refused without it, and the other way round. " +
			"The roots, and the children of each node, stand in one order: by rank where the writer gave a place, " +
			"else by when each was made, so a new node comes last and no node moves. " +
			"A thread nothing places in the tree, such as an agent's status post or a person's thread with no requirement, is not in it. " +
			"An ask or comment written under a node carries under, that node's dispatch:// address. " +
			"A requirement, check or criterion that is gone carries state rejected, rejected_by and rejected_at, and keeps what stands under it; " +
			"one its own writer withdrew (the same session or token, or the same person acting directly, not through a session, a token or the command bar) " +
			"carries state withdrawn, withdrawn_by and withdrawn_at while something listed stands under it, " +
			"and is not listed with nothing under it. " +
			"So does an ask that was retracted, with its question and withdrawn_by and withdrawn_at from its resolution. " +
			"A comment or message that was deleted carries state deleted, no text, deleted_by and deleted_at while something listed stands under it, " +
			"and is not listed with nothing under it. " +
			"Each comment on a document's text carries on: the document's address, its slug and the words it quotes. " +
			"An answered ask carries its answer, a requirement, check or criterion its revision, and a check what it serves. " +
			"A comment that is not deleted, and an open ask but an approval request, carries words_revision, the revision of its words: " +
			"send it in the PATCH that edits them, and the edit is refused where they changed since. " +
			"A comment that is not deleted carries failed_deliveries where the newest delivery attempt to one of its mentions failed: " +
			"that attempt for each such mention, as the comment's own read gives it. " +
			"A supersession of a branch is no node: supersession on the branch's head carries it, with of answer where the head is the " +
			"ask's current answer, superseded on each row of the branch names it, and superseded_answers on an ask lists each answer " +
			"that has one. Its state is settled where a person agreed to it or the branch holds no requirement that is not gone, " +
			"and proposed while a requirement of the branch waits for a person's agreement. " +
			"may_write and may_settle say whether the caller may write and settle the issue's nodes. " +
			"Once a requirement, check or criterion of the issue is made or moved, the cursor of an earlier page is refused: read the first page again. " +
			"It cannot go with branch, kind or comments_before. " +
			"An invisible node answers as missing.",
		Handler:  (&server{Server: s}).getIssueTreeV2,
		Resource: "issues", Kind: core.KindItemForAPI, Key: "{key}",
		Query: apiissues.IssueTreeQuery{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: displaymodel.IssueTreeRead{}},
		Refusals: core.StoredVersionRefusals([]apicode.Refusal{
			core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal,
			{Condition: apicode.TreeQueryInvalid, Code: apicode.InvalidQuery},
			{Condition: apicode.TreeBranchMissing, Code: apicode.NotFound},
			{Condition: apicode.TreeNodeTooLargeForPage, Code: apicode.TreeNodeTooLarge},
			{Condition: apicode.ReferencedBlockIndexOwed, Code: apicode.BlockIndexOwed},
		}...),
	}
})
