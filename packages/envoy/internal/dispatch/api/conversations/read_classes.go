package conversations

import (
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

const (
	asOfDeletedMessageAtACut = "A message deleted after the cut reads as deleted, with its deleted_at, and the answer leaves out its body and names it in " +
		contracts.DispatchAsOfAbsentHeader + "."

	asOfPostBlocksAtACut = "At a cut include=blocks is 400 " + contracts.DispatchAsOfNotServed + ", because the blocks of a comment and of a message keep no past state."

	asOfCommentV2AtACut = "At a cut the route reads the comment and the replies below it as they stood at the cut, gives suggestion_decision only where the decision was made by then, and gives no replaced_session. " +
		"A comment made after the cut is 404 COMMENT_NOT_FOUND. " + core.AsOfDeletedCommentAtACut + " " + asOfPostBlocksAtACut

	asOfMessageV2AtACut = "At a cut the route reads the conversation as it stood at the cut, each message with the text that it had then, and holds session= to the messages that it held then. " +
		"Whether that session replaced the one that the root targets, which replaced_session names, is what the listener says now, not at the cut. " +
		"A message made after the cut is 404 MESSAGE_NOT_FOUND. " + asOfDeletedMessageAtACut + " " + asOfPostBlocksAtACut

	asOfIssueCommentsV2AtACut = core.AsOfCommentListAtACut + " An issue made after the cut is 404 ISSUE_NOT_FOUND."

	asOfIssueMessagesV2AtACut = "At a cut the route lists the message threads that existed then, each message with the text that it had at the cut. " +
		asOfDeletedMessageAtACut + " An issue made after the cut is 404 ISSUE_NOT_FOUND."

	requiredByThePostTypes = "packages/envoy-client and the web app read a post of the present as a Comment or a Message of packages/contracts, whose type requires this member."
)

func asOfPostHistoryAtACut(post string) string {
	return "At a cut the route answers only the entries that the " + post + "'s edits and deletes at or before the cut wrote, newest first, paged by ?before= as now. " +
		asOfDeletionMarkAtACut(post)
}

func asOfCorrectionsAtACut(post, missing string) string {
	return "At a cut the route answers only the corrections that the " + post + "'s edits and deletes at or before the cut wrote, and after, before, limit, offset and total count these alone. " +
		"A " + post + " made after the cut is 404 " + missing + ". " + asOfDeletionMarkAtACut(post)
}

func asOfDeletionMarkAtACut(post string) string {
	return "deleted_at and deleted_by are the " + post + "'s present values, so a " + post + " deleted after the cut answers as a deleted " + post + " answers now."
}

func commentFieldsV2(prefix string) []asof.AbsentField {
	return stillRequiredPostFields(prefix, asof.CommentFields(prefix), "body", "reply_block/text", "reply_block/removed",
		"anchor/orphaned", "anchor/block_id", "deliveries/*/state", "deliveries/*/reply_id", "deliveries/*/envelope_id",
		"deliveries/*/resolve_error", "deliveries/*/created_at", "deliveries/*/delivery", "deliveries/*/session_id")
}

func messageFieldsV2(prefix string) []asof.AbsentField {
	return stillRequiredPostFields(prefix, asof.MessageFields(prefix), "body", "reply_block/text", "reply_block/removed",
		"deliveries/*/state", "deliveries/*/reply_id", "deliveries/*/envelope_id", "deliveries/*/created_at",
		"deliveries/*/requested_by", "deliveries/*/delivery", "deliveries/*/session_id")
}

func stillRequiredPostFields(prefix string, fields []asof.AbsentField, members ...string) []asof.AbsentField {
	pointers := make([]string, len(members))
	for index, member := range members {
		pointers[index] = prefix + "/" + member
	}
	return asof.StillRequiring(requiredByThePostTypes, fields, pointers...)
}
