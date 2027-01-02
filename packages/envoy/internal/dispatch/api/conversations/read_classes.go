package conversations

import (
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const (
	asOfDeletedMessageAtACut = "A message deleted after the cut reads as deleted, with its deleted_at, and the answer leaves out its body and names it in " +
		contracts.DispatchAsOfAbsentHeader + "."

	asOfCommentV2AtACut = "At a cut the route reads the comment and the replies below it as they stood at the cut, and gives suggestion_decision only where the decision was made by then. " +
		"It gives replaced_session only for a direct post that the caller reads as the successor of its session, which is what the listener says now, not at the cut. " +
		"A comment made after the cut is 404 COMMENT_NOT_FOUND. " + core.AsOfDeletedCommentAtACut + " " +
		"At a cut include=blocks is 400 " + contracts.DispatchAsOfNotServed + ", because the blocks of a comment keep no past state."

	asOfIssueCommentsV2AtACut = core.AsOfCommentListAtACut + " An issue made after the cut is 404 ISSUE_NOT_FOUND."
)

func asOfPostHistoryAtACut(post string) string {
	return "At a cut the route answers only the entries that the " + post + "'s edits and deletes at or before the cut wrote, newest first, paged by ?before= as now. " +
		asOfDeletionMarkAtACut(post)
}

func asOfCommentCorrectionsAtACut() string {
	return "At a cut the route answers only the corrections that the comment's edits and deletes at or before the cut wrote, and after, before, limit, offset and total count these alone. " +
		"A comment made after the cut is 404 COMMENT_NOT_FOUND. " + asOfDeletionMarkAtACut("comment")
}

func asOfDeletionMarkAtACut(post string) string {
	return "deleted_at and deleted_by are the " + post + "'s present values, so a " + post + " deleted after the cut answers as a deleted " + post + " answers now."
}
