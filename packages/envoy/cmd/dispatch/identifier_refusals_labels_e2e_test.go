//go:build e2e

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func init() {
	registerIdentifierWritingBuilder(
		"issue-labels-create-v1",
		identifierEntryKey{
			Method:  http.MethodPost,
			Pattern: "/api/v1/issues",
			Field:   "labels[]",
			Branch:  "default",
		},
		[]string{"leading", "interior", "trailing", "only", "ordinary", "lf", "crlf"},
		buildIssueLabelsCreateV1,
	)
}

// identifierIssueCreateTables are the tables an accepted POST /api/v1/issues or /api/v2/issues
// (api.createIssueFrom) changes beyond its issue and near-copy rows: the spec document's rows and
// the triggers its inserts fire, the related-item check's record, and what the workers the create
// starts write, the search index (api.RunSearchItemsWorker), the keyword fill (textversions.Run)
// and the refresh of a new project's term statistics (api.ensureSearchTermStats), which also
// drains the search_term_queue rows the create's triggers wrote.
var identifierIssueCreateTables = []string{
	"artifact_version_counts", "artifact_version_forms", "artifact_versions", "artifacts", "doc_updates", "document_block_versions", "document_indexed_versions",
	"document_search", "embeddings", "issue_resolved", "issue_sessions", "projects",
	"question_document_revisions", "question_owner_revisions", "question_version_revisions",
	"reference_excerpt_freshness", "refs_grammar_owed", "related_checks", "search_coverage_issues",
	"search_items", "search_term_queue", "search_term_stats", "search_term_totals",
	"search_text_versions",
}

// The tables a write's own statements, the triggers they fire and the workers it starts write,
// each set named once from its writer; identifierRouteWriteTables gives each route the sets its
// handler reaches.
var (
	// The issue_sessions row the events trigger events_issue_sessions_inserted writes for a
	// session's first event on an issue.
	identifierSessionIssueWrites = []string{"issue_sessions"}
	// The owner row whose last_seq an event's append moves (events.Broker.QueueAppendWithLogins):
	// a project's for a project-owned event, a document's for a document-owned one.
	identifierProjectEventWrites  = []string{"projects"}
	identifierDocumentEventWrites = []string{"artifacts"}
	// The search_items_queue triggers of artifacts, asks, comments, issues, messages and
	// document_search queue a row for each row a write changes (migration
	// 20261201082432_search_items_queue.up.sql), and the search index (api.RunSearchItemsWorker)
	// drains it and rewrites that row's search_items row. A snapshot taken right after an accepted
	// write, with no settle between, holds the queue row.
	identifierSearchIndexWrites = []string{"search_items_queue", "search_items"}
	// The queue rows the search_term_queue triggers of asks, comments, issues, messages and
	// document_search write for the term statistics.
	identifierTermQueueWrites = []string{"search_term_queue"}
	// The keyword fill (textversions.Run) records the item version of each event of a project
	// (textversions' insertVersionsQuery; newVersion refuses an event of no project), and decides
	// an issue version's spec vector (textversions' spec sweep).
	identifierKeywordFillWrites  = []string{"search_text_versions"}
	identifierIssueVersionWrites = []string{"search_text_versions_spec"}
	// The display trees a write stores for the texts it committed (api's storeDisplayTreesIn, on a
	// goroutine of its own where storeTreesDetached exists). At B ccd91893 and H a document write
	// stores none, and the first display read of its text stores it (api/text_trees.go:39-40); W's
	// stores its version's tree (docs' storeVersionTrees).
	identifierDisplayTreeWrites = []string{"text_trees"}
	// An item's block index (refs.planItemBlocks, refs.TombstoneItem) for a comment, an ask and a
	// message.
	identifierCommentBlockWrites = []string{"comment_blocks", "comment_block_texts", "comment_block_state"}
	identifierAskBlockWrites     = []string{"ask_blocks", "ask_block_texts", "ask_block_state"}
	identifierMessageBlockWrites = []string{"message_blocks", "message_block_state"}
	// A comment list's watermark and mark, which the comments, comment_mentions and
	// comment_deliveries triggers raise (comments_watermark, comment_list_mark).
	identifierCommentListWrites = []string{"comment_watermarks", "comment_list_marks"}
	// The embedding window state an item's write stores or tombstones (refs.queueWindows).
	identifierItemWindowWrites = []string{"embedding_window_states"}
	// The owner repair meaning_vectors_owner_changed queues in the delete's own transaction as the
	// delete takes a comment, a message or a document out of its project (migration
	// 20261215213326:21-107, the triggers of 20261212052523, 20261212052524 and 20261212052525, at B
	// ccd91893 and H; W has no such table). The inventory effects of the routes' entries name it too,
	// for the requests built from those alone (actRowExtraTables).
	identifierOwnerRepairWrites = []string{"meaning_vectors_owner_repairs"}
	// The asker's own follow of the ask it opens (asks.Follow).
	identifierAskFollowerWrites = []string{"ask_followers"}
	// The question-map revisions the artifact_versions, artifacts, asks and artifact_deletions
	// triggers bump (question_document_bump, question_version_bump).
	identifierVersionQuestionWrites = []string{"question_document_revisions", "question_version_revisions"}
	// A markdown version's triggers (document_block_versions_owe, artifact_versions_document_search,
	// refs_grammar_owe_version) and the index its write runs (refs.BlockIndexing.Queue's indexed
	// version, refs.QueueRecordExcerpts' freshness).
	identifierDocumentVersionWrites = []string{"document_block_versions", "document_indexed_versions", "document_search", "reference_excerpt_freshness", "refs_grammar_owed"}
	// The kept count of a document's versions, which the statement triggers on artifact_versions
	// move as a write inserts or deletes versions (migration 20261203071001:27-37, their function
	// 20261203071000:60-105) at B ccd91893 and H; W has no such table.
	identifierVersionCountWrites = []string{"artifact_version_counts"}
	// The form row each document version's insert writes in the statement that inserts the version
	// (versions.Insert, versions/versions.go:706-750 at B ccd91893 and H), which the delete of a
	// document's versions deletes with them (versions.DeleteVersionsOf, :424-426). A file version's
	// insert writes none (api/artifacts.go:835-838 at B, :846-849 at H), so an agent's upload, which
	// holds files alone, leaves the table as it was. W has no such table.
	identifierVersionFormWrites = []string{"artifact_version_forms"}
	// The blocks and block texts a version's block index writes (refs.BlockIndexing.Queue).
	identifierDocumentBlockWrites = []string{"document_blocks", "document_block_texts"}
	// A live document's appended update and its compaction mark (docs' appendUpdatesStatement).
	identifierDocumentAppendWrites = []string{"doc_updates", "doc_compaction_owed"}
	// The edit notice a version write records (docs.recordEditNotice).
	identifierEditNoticeWrites = []string{"document_edit_notices"}
	// The related-item check's record (api.recordRelatedChecks) and the term statistics refresh it
	// starts for a project with no totals row (api.ensureSearchTermStats).
	identifierRelatedCheckWrites = []string{"related_checks", "search_term_stats", "search_term_totals"}
	// The change log the session group and delivery settings triggers append (delivery_change_log).
	identifierDeliveryChangeWrites = []string{"delivery_changes"}
	// The person's read mark of the thread an answer moves (api's moveThreadReadIn).
	identifierThreadReadWrites = []string{"user_threads"}
	// An issue's embedding row and its coverage row, which its title's triggers write
	// (embeddings_enqueue_issue, search_coverage_issues_refresh) and a version of its primary
	// document's insert refreshes: artifact_versions_issue_embeddings_enqueue (migration 0140:57-58
	// at W 6cece6d2, :68-69 at B ccd91893 and H, its function as 20261209083726:18-31 writes it) and
	// search_coverage_artifact_versions_rows (20261124011834:462-463 at W, :467-468 at B and H,
	// through search_coverage_issue_refresh at :211 at W, :216 at B and H), the same statements at all
	// three.
	identifierIssueTextWrites = []string{"embeddings", "search_coverage_issues"}
	// The stamp of the task count that a write of an issue's primary document records, in the
	// statement that writes the count (docs' recordTaskProgressStatement and stampTaskProgress,
	// docs/task_progress.go:58-74 at B ccd91893 and H, migration 20261209152803): the issue's
	// creation (docs.RecordTaskProgress, docs/new_document.go:287, in the docs.WriteDocumentText of
	// api.createIssueFrom, api/issue_create.go:543 at B, :546 at H) and a version of its spec (docs'
	// writeVersionTx, docs/mutation.go:3644 at B, :3645 at H). W's count (docs/task_progress.go:33-41
	// at W 6cece6d2) stamps nothing, and W has no such table.
	identifierTaskProgressWrites = []string{"issue_task_progress_rules"}
	// A design-gate publish records a change of the issue's stored record in design_gate_changes and
	// writes its publication row in design_gate_publications, in the transaction that writes
	// design_gates (api's writeDesignGates, api/issue_design_gates.go:295 and :310-316 at B ccd91893,
	// :297 and :312-318 at H); W has neither table. PUT /api/v1/issues/{key}/design-gates and PATCH
	// /api/v2/issues/{key}'s design_gates both write through it.
	identifierDesignGateWrites = []string{"design_gate_changes", "design_gate_publications"}
	// An upload that versions a document with the text it already holds renders no tree, so its
	// index takes the unrendered path (docs' indexDocument, docs/reference_excerpts.go:169 at B
	// ccd91893 and H): it owes the document's excerpts whole (refs.OweExcerpts, queued at
	// reference_excerpts.go:356, its insert at refs/excerpts.go:724), and it leaves owed the forms
	// row the version's insert queues (artifact_versions_refs_forms_owed, migration
	// 20261117025904:28, inserting at 20261117025900:67), which only a rendered index that wins its
	// revision fence settles in the same write (reference_excerpts.go:339).
	identifierUnrenderedVersionWrites = []string{"reference_excerpt_owed", "refs_forms_owed"}
)

// The sets each kind of write reaches, beside the ones its own route adds.
var (
	identifierCommentWrite = [][]string{identifierCommentBlockWrites, identifierCommentListWrites, identifierSessionIssueWrites,
		identifierSearchIndexWrites, identifierTermQueueWrites, identifierKeywordFillWrites, identifierDisplayTreeWrites}
	identifierCommentDelete = [][]string{identifierCommentBlockWrites, identifierCommentListWrites, identifierItemWindowWrites,
		identifierOwnerRepairWrites, identifierSessionIssueWrites, identifierSearchIndexWrites, identifierTermQueueWrites, identifierKeywordFillWrites}
	identifierAskWrite = [][]string{identifierAskBlockWrites, identifierSessionIssueWrites, identifierSearchIndexWrites,
		identifierTermQueueWrites, identifierKeywordFillWrites, identifierDisplayTreeWrites}
	identifierMessageWrite = [][]string{identifierMessageBlockWrites, identifierSessionIssueWrites, identifierSearchIndexWrites,
		identifierTermQueueWrites, identifierKeywordFillWrites, identifierDisplayTreeWrites}
	// A message to agents or a broadcast names no issue and no project, so it writes no
	// issue_sessions row, queues no search item (messages_search_items_queue skips a message of no
	// issue) and records no keyword version.
	identifierDirectMessageWrite = [][]string{identifierMessageBlockWrites, identifierTermQueueWrites, identifierDisplayTreeWrites}
	identifierMessageDelete      = [][]string{identifierMessageBlockWrites, identifierItemWindowWrites, identifierOwnerRepairWrites, identifierSessionIssueWrites,
		identifierSearchIndexWrites, identifierTermQueueWrites, identifierKeywordFillWrites}
	identifierDocumentVersion = [][]string{identifierDocumentVersionWrites, identifierVersionQuestionWrites, identifierVersionCountWrites,
		identifierVersionFormWrites, identifierSearchIndexWrites, identifierTermQueueWrites}
	identifierDocumentText = append(slices.Clone(identifierDocumentVersion),
		identifierDocumentBlockWrites, identifierDocumentAppendWrites, identifierDisplayTreeWrites)
	// An accepted suggestion of an issue's spec writes a version of the issue's primary document in
	// the request's own transaction (api's commentActionAs through docs.NamedVersion and
	// writeVersionTx, api/comment_actions.go:744 at W 6cece6d2, :785 at B ccd91893 and H), so it
	// refreshes the issue's embedding and coverage rows and stamps its task count, the keyword fill
	// records the issue's new version (the rule for artifact.version, textversions/rules.go:91) and its
	// spec vector pass marks the version that one replaced (textversions/specvectors.go:242).
	identifierSuggestionSettleWrites = append(slices.Clone(identifierDocumentVersion),
		identifierDocumentBlockWrites, identifierEditNoticeWrites, identifierCommentListWrites, identifierSessionIssueWrites, identifierDisplayTreeWrites,
		identifierIssueTextWrites, identifierTaskProgressWrites, identifierKeywordFillWrites, identifierIssueVersionWrites)
)

// identifierRouteWriteTables is, by route ("METHOD pattern"), the sets of tables its handler and
// the workers its request starts write beyond the default compared set and the inventory effects.
var identifierRouteWriteTables = map[string][][]string{
	"POST /api/v1/issues": {identifierIssueCreateTables, identifierTaskProgressWrites},
	"POST /api/v2/issues": {identifierIssueCreateTables, identifierTaskProgressWrites},
	"PATCH /api/v1/issues/{key}": {identifierIssueTextWrites, identifierSessionIssueWrites, identifierSearchIndexWrites,
		identifierTermQueueWrites, identifierKeywordFillWrites, identifierIssueVersionWrites},
	"PATCH /api/v2/issues/{key}": {identifierIssueTextWrites, identifierSessionIssueWrites, identifierSearchIndexWrites,
		identifierTermQueueWrites, identifierKeywordFillWrites, identifierIssueVersionWrites, identifierDesignGateWrites},

	"POST /api/v1/issues/{key}/claim":                      {identifierSessionIssueWrites},
	"DELETE /api/v1/issues/{key}/claim":                    {identifierSessionIssueWrites},
	"PUT /api/v2/issues/{key}/claim":                       {identifierSessionIssueWrites},
	"DELETE /api/v2/issues/{key}/claim":                    {identifierSessionIssueWrites},
	"POST /api/v1/issues/{key}/status-change":              {identifierSessionIssueWrites},
	"POST /api/v1/issues/{key}/handoffs/{phase}":           {identifierSessionIssueWrites},
	"POST /api/v2/issues/{key}/handoffs":                   {identifierSessionIssueWrites},
	"POST /api/v1/results/{id}/retract":                    {identifierSessionIssueWrites},
	"PUT /api/v2/results/{id}/state":                       {identifierSessionIssueWrites},
	"POST /api/v1/artifacts/{id}/plan-reviews":             {identifierSessionIssueWrites},
	"POST /api/v2/artifacts/{id}/plan-reviews":             {identifierSessionIssueWrites},
	"POST /api/v1/messages/{id}/deliveries":                {identifierSessionIssueWrites},
	"PUT /api/v1/asks/{id}/followers/{session_id}":         {identifierSessionIssueWrites},
	"DELETE /api/v1/asks/{id}/followers/{session_id}":      {identifierSessionIssueWrites},
	"PUT /api/v2/asks/{id}/followers/{session_id}":         {identifierSessionIssueWrites},
	"DELETE /api/v2/asks/{id}/followers/{session_id}":      {identifierSessionIssueWrites},
	"PUT /api/v1/comments/{id}/followers/{session_id}":     {identifierSessionIssueWrites},
	"DELETE /api/v1/comments/{id}/followers/{session_id}":  {identifierSessionIssueWrites},
	"DELETE /api/v1/issues/{key}/subscribers/{session_id}": {identifierSessionIssueWrites},
	"DELETE /api/v2/issues/{key}/subscribers/{session_id}": {identifierSessionIssueWrites},
	"POST /api/v1/issues/{key}/results":                    {identifierSessionIssueWrites, identifierDisplayTreeWrites},
	"POST /api/v1/issues/{key}/constraints":                {identifierDisplayTreeWrites},
	"POST /api/v1/issues/{key}/nodes/{id}/findings":        {identifierDisplayTreeWrites},
	"POST /api/v1/issues/{key}/risks":                      {identifierDisplayTreeWrites},
	// The three review routes share recordReview, which stores the display tree of the reason it
	// recorded after its commit (api/reviews.go:594 at W 6cece6d2, :633 at B ccd91893, :634 at H). Every
	// review stores the tree of its own reason, so each route declares it, whichever runs first.
	"POST /api/v1/artifacts/{id}/reviews":                   {identifierDisplayTreeWrites},
	"POST /api/v1/artifacts/{id}/versions/{number}/reviews": {identifierDisplayTreeWrites},
	"POST /api/v2/artifacts/{id}/reviews":                   {identifierDisplayTreeWrites},
	// The status write records the event id it appended (its route's insert into event_write_ids,
	// queueWriteID: api/route_api_v2_issues_{key}_status-writes+post.go:118 at W 6cece6d2, :117 at B
	// ccd91893, :118 at H). One route row serves both versions.
	"POST /api/v1/issues/{key}/status-writes": {identifierSessionIssueWrites, {"event_write_ids"}},
	"POST /api/v2/issues/{key}/status-writes": {identifierSessionIssueWrites, {"event_write_ids"}},
	// The v2 retry runs v1's (api's retryMessageDelivery, api/message_delivery.go:59 at W 6cece6d2,
	// :63 at B ccd91893, :64 at H), whose message.delivery event names the message's issue and its
	// session.
	"POST /api/v2/messages/{id}/deliveries": {identifierSessionIssueWrites},
	// The v2 record runs v1's (api's recordCheckResultFrom, api/results.go:169 at W 6cece6d2, :165 at B
	// ccd91893 and :166 at H): its result.recorded event (:692 at W, :686 at B, :689 at H) and the
	// display trees it stores (:202 at W, :198 at B, :199 at H).
	"POST /api/v2/issues/{key}/results": {identifierSessionIssueWrites, identifierDisplayTreeWrites},
	// The warning build marks the issue's project on each accepted holder publication (api's
	// putIssueRoleHoldersFrom); later builds write no mark.
	"PUT /api/v1/issues/{key}/role-holders":            {identifierSessionIssueWrites, {"project_role_holder_marks"}},
	"PUT /api/v2/issues/{key}/role-holder-set":         {identifierSessionIssueWrites, {"project_role_holder_marks"}},
	"PUT /api/v2/issues/{key}/role-holder-session-set": {identifierSessionIssueWrites, {"project_role_holder_marks"}},
	"PUT /api/v1/issues/{key}/design-gates":            {identifierDesignGateWrites},

	"POST /api/v1/issues/{key}/comments":    identifierCommentWrite,
	"POST /api/v2/issues/{key}/comments":    identifierCommentWrite,
	"POST /api/v1/artifacts/{id}/comments":  append(slices.Clone(identifierCommentWrite), identifierDocumentEventWrites),
	"POST /api/v2/artifacts/{id}/comments":  append(slices.Clone(identifierCommentWrite), identifierDocumentEventWrites),
	"PATCH /api/v1/comments/{id}":           identifierCommentWrite,
	"PATCH /api/v2/comments/{id}":           identifierCommentWrite,
	"PUT /api/v2/comments/{id}/body":        identifierCommentWrite,
	"POST /api/v1/comments/{id}/reply":      identifierCommentWrite,
	"POST /api/v2/comments/{id}/replies":    identifierCommentWrite,
	"DELETE /api/v1/comments/{id}":          identifierCommentDelete,
	"DELETE /api/v2/comments/{id}":          identifierCommentDelete,
	"POST /api/v1/comments/{id}/resolve":    {identifierCommentListWrites, identifierSessionIssueWrites},
	"POST /api/v1/comments/{id}/deliveries": {identifierCommentListWrites, identifierSessionIssueWrites},
	"POST /api/v2/comments/{id}/deliveries": {identifierCommentListWrites, identifierSessionIssueWrites},
	"POST /api/v1/comments/{id}/accept":     identifierSuggestionSettleWrites,
	"PUT /api/v2/comments/{id}/state":       identifierSuggestionSettleWrites,
	// A reject's suggestion.rejected and a reopen's comment.reopened name the comment's issue and
	// their session (api's commentActionAs, api/comment_actions.go:776 at W 6cece6d2, :817 at B
	// ccd91893 and H; reopenCommentAs, :209 at W, :238 at B and H).
	"POST /api/v1/comments/{id}/reject": {identifierCommentListWrites, identifierSessionIssueWrites},
	"POST /api/v1/comments/{id}/reopen": {identifierCommentListWrites, identifierSessionIssueWrites},

	"POST /api/v1/issues/{key}/asks": append(slices.Clone(identifierAskWrite), identifierAskFollowerWrites, identifierRelatedCheckWrites),
	"POST /api/v2/issues/{key}/asks": append(slices.Clone(identifierAskWrite), identifierAskFollowerWrites, identifierRelatedCheckWrites),
	"POST /api/v1/artifacts/{id}/asks": append(slices.Clone(identifierAskWrite), identifierAskFollowerWrites, identifierRelatedCheckWrites,
		identifierDocumentEventWrites, identifierVersionQuestionWrites),
	"POST /api/v2/artifacts/{id}/asks": append(slices.Clone(identifierAskWrite), identifierAskFollowerWrites, identifierRelatedCheckWrites,
		identifierDocumentEventWrites, identifierVersionQuestionWrites),
	"POST /api/v1/artifacts/{id}/approval-requests": append(slices.Clone(identifierAskWrite), identifierAskFollowerWrites),
	"POST /api/v2/artifacts/{id}/approval-requests": append(slices.Clone(identifierAskWrite), identifierAskFollowerWrites),
	"PATCH /api/v1/asks/{id}":                       identifierAskWrite,
	"PATCH /api/v2/asks/{id}":                       identifierAskWrite,
	"POST /api/v1/asks/{id}/resolve":                identifierAskWrite,
	"POST /api/v1/asks/{id}/decline":                identifierAskWrite,
	"POST /api/v1/asks/{id}/answer":                 append(slices.Clone(identifierAskWrite), identifierThreadReadWrites),
	"PUT /api/v2/asks/{id}/state":                   append(slices.Clone(identifierAskWrite), identifierThreadReadWrites),

	"POST /api/v1/issues/{key}/messages":        identifierMessageWrite,
	"POST /api/v2/issues/{key}/messages":        identifierMessageWrite,
	"PATCH /api/v1/messages/{id}":               identifierMessageWrite,
	"PATCH /api/v2/messages/{id}":               identifierMessageWrite,
	"DELETE /api/v1/messages/{id}":              identifierMessageDelete,
	"DELETE /api/v2/messages/{id}":              identifierMessageDelete,
	"POST /api/v1/agents/{session_id}/messages": identifierDirectMessageWrite,
	"POST /api/v2/agents/{session_id}/messages": identifierDirectMessageWrite,
	"POST /api/v1/broadcasts":                   identifierDirectMessageWrite,
	"POST /api/v2/broadcasts":                   identifierDirectMessageWrite,
	// A reply settles the attempt of the message it answers (api's answerMessageDelivery, its update
	// at api/message_delivery.go:1457 at W 6cece6d2, :1538 at B ccd91893, :1539 at H), and the v2
	// reply runs v1's. B keeps a delivery intent beside each attempt (delivery_intents), compared
	// with it.
	"POST /api/v1/messages/{id}/reply":   append(slices.Clone(identifierMessageWrite), []string{"message_deliveries", "delivery_intents"}),
	"POST /api/v2/messages/{id}/replies": append(slices.Clone(identifierMessageWrite), []string{"message_deliveries", "delivery_intents"}),

	"POST /api/v1/issues/{key}/artifacts":                   append(slices.Clone(identifierDocumentText), identifierSessionIssueWrites, identifierUnrenderedVersionWrites),
	"POST /api/v2/issues/{key}/artifacts":                   append(slices.Clone(identifierDocumentText), identifierSessionIssueWrites, identifierUnrenderedVersionWrites),
	"POST /api/v1/projects/{key}/artifacts":                 append(slices.Clone(identifierDocumentText), identifierUnrenderedVersionWrites),
	"POST /api/v2/projects/{key}/artifacts":                 append(slices.Clone(identifierDocumentText), identifierUnrenderedVersionWrites),
	"POST /api/v1/artifacts/{id}/edits":                     append(slices.Clone(identifierDocumentText), identifierSessionIssueWrites),
	"POST /api/v2/artifacts/{id}/edits":                     append(slices.Clone(identifierDocumentText), identifierSessionIssueWrites),
	"POST /api/v1/issues/{key}/artifacts/{slug}/edits":      append(slices.Clone(identifierDocumentText), identifierSessionIssueWrites),
	"POST /api/v1/projects/{key}/artifacts/{slug}/edits":    append(slices.Clone(identifierDocumentText), identifierDocumentEventWrites),
	"POST /api/v1/artifacts/{id}/versions":                  append(slices.Clone(identifierDocumentVersion), identifierSessionIssueWrites),
	"POST /api/v2/artifacts/{id}/versions":                  append(slices.Clone(identifierDocumentVersion), identifierSessionIssueWrites),
	"POST /api/v1/issues/{key}/artifacts/{slug}/versions":   append(slices.Clone(identifierDocumentVersion), identifierSessionIssueWrites),
	"POST /api/v1/projects/{key}/artifacts/{slug}/versions": append(slices.Clone(identifierDocumentVersion), identifierDocumentEventWrites),
	"POST /api/v1/agents/{session_id}/artifacts":            {identifierVersionQuestionWrites, identifierVersionCountWrites},
	"POST /api/v2/agents/{session_id}/artifacts":            {identifierVersionQuestionWrites, identifierVersionCountWrites},
	// An untouched document's removal deletes its rows at W, B ccd91893 and H (api's removeArtifact,
	// api/artifact_removal.go:227 at B and H), its versions and appended updates with it. At B and H
	// the version delete's trigger moves its version count and the artifacts row's delete cascades it
	// (migration 20261203071000:56), that delete's trigger queues the owner repair of its blocks
	// (meaning_vectors_artifact_deleted, 20261212052523:7), and the removal clears the window state
	// its window arm stamped (artifact_removal.go:613).
	"DELETE /api/v1/artifacts/{id}": append(slices.Clone(identifierDocumentVersion), identifierSessionIssueWrites, identifierDocumentEventWrites,
		identifierDocumentAppendWrites, identifierOwnerRepairWrites, identifierItemWindowWrites, []string{"artifact_versions"}),
	"DELETE /api/v2/artifacts/{id}": append(slices.Clone(identifierDocumentVersion), identifierSessionIssueWrites, identifierDocumentEventWrites,
		identifierDocumentAppendWrites, identifierOwnerRepairWrites, identifierItemWindowWrites, []string{"artifact_versions"}),
	"PATCH /api/v1/artifacts/{id}":                           {identifierSearchIndexWrites, identifierSessionIssueWrites},
	"PATCH /api/v2/artifacts/{id}":                           {identifierSearchIndexWrites, identifierSessionIssueWrites},
	"DELETE /api/v1/artifacts/{id}/subscribers/{session_id}": {identifierDocumentEventWrites},
	"DELETE /api/v2/artifacts/{id}/subscribers/{session_id}": {identifierDocumentEventWrites},
	// A rebuild names its actor on the document's pending-settlement row with no settle timer
	// armed (docs.recordLatestEditSource), and the refs delete of its re-index owes the forms drain
	// (refs_forms_owe_deleted).
	"POST /api/v1/artifacts/{id}/rebuild": append(slices.Clone(identifierDocumentVersion), identifierDocumentBlockWrites, identifierEditNoticeWrites,
		identifierDisplayTreeWrites, []string{"doc_settlements_pending", "refs_forms_owed"}),
	"POST /api/v2/artifacts/{id}/rebuilds": append(slices.Clone(identifierDocumentVersion), identifierDocumentBlockWrites, identifierEditNoticeWrites,
		identifierDisplayTreeWrites, []string{"doc_settlements_pending", "refs_forms_owed"}),
	// The conversion retires the pre-mortem document (docs' documentRetirement) and stores its
	// node texts' display trees.
	"POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert": {identifierSessionIssueWrites, identifierDocumentEventWrites,
		identifierDisplayTreeWrites, {"artifact_retirements"}},

	"POST /api/v1/delivery/session-groups":        {identifierDeliveryChangeWrites},
	"POST /api/v2/session-groups":                 {identifierDeliveryChangeWrites},
	"PATCH /api/v1/delivery/session-groups/{id}":  {identifierDeliveryChangeWrites},
	"PATCH /api/v2/session-groups/{id}":           {identifierDeliveryChangeWrites},
	"DELETE /api/v1/delivery/session-groups/{id}": {identifierDeliveryChangeWrites},
	"DELETE /api/v2/session-groups/{id}":          {identifierDeliveryChangeWrites},
	"PUT /api/v1/settings/delivery":               {identifierDeliveryChangeWrites},
	"PUT /api/v2/settings/delivery":               {identifierDeliveryChangeWrites},

	"PUT /api/v1/projects/{key}/architecture-sources/{owner}/{repo}":    {identifierProjectEventWrites},
	"PUT /api/v2/projects/{key}/architecture-sources/{owner}/{repo}":    {identifierProjectEventWrites},
	"DELETE /api/v1/projects/{key}/architecture-sources/{owner}/{repo}": {identifierProjectEventWrites},
	"DELETE /api/v2/projects/{key}/architecture-sources/{owner}/{repo}": {identifierProjectEventWrites},
	"PUT /api/v1/projects/{key}/spec-sources/{owner}/{repo}":            {identifierProjectEventWrites},
	"DELETE /api/v1/projects/{key}/spec-sources/{owner}/{repo}":         {identifierProjectEventWrites},
	"PUT /api/v1/projects/{key}/controller":                             {identifierProjectEventWrites},
	"PUT /api/v2/projects/{key}/controller":                             {identifierProjectEventWrites},
	"PUT /api/v1/me/issues/{key}/state":                                 {identifierProjectEventWrites},
	"PUT /api/v1/me/asks/{id}/snooze":                                   {identifierProjectEventWrites},
	"PATCH /api/v2/me/marks":                                            {identifierProjectEventWrites},
	// A mark of an agent pins or unpins it (api's writeUserAgentStateIn); a mark of an issue appends
	// the person's state event to the issue's project.
	"PATCH /api/v2/me/marks/{kind}/{id}":       {identifierProjectEventWrites, {"user_agent_pin"}},
	"PUT /api/v1/me/agents/{session_id}/state": {{"user_agent_pin"}},
	// A new project takes its place in the project order (api's createProjectFrom, which both
	// versions' creates run). At B and H its row's rank order differs from the absent row's, so the
	// row's trigger advances the project's delivery rank revision (migration 20261212070554), a
	// table W has none of.
	"POST /api/v1/projects": {{"project_rank_orders", "delivery_rank_project_revisions"}},
	"POST /api/v2/projects": {{"project_rank_orders", "delivery_rank_project_revisions"}},
	// A Legion daemon's setting resets the project's cursor in its transaction (legion's
	// resetCursor), and its notice reaches the Legion intake (legion's Intake.SettingsChanged), whose
	// whole read records legion_reads (legion's recordRead) and wakes the facts consumer, which
	// records issue_facts_computed (legionfacts.Run).
	"PUT /api/v1/projects/{key}/legion/daemon": {{"legion_reads", "legion_event_cursors", "issue_facts_computed"}},
	"PUT /api/v2/projects/{key}/legion/daemon": {{"legion_reads", "legion_event_cursors", "issue_facts_computed"}},
}

// identifierRouteWrites is the tables identifierRouteWriteTables names for the route, each once.
func identifierRouteWrites(method, pattern string) []string {
	var tables []string
	for _, set := range identifierRouteWriteTables[method+" "+pattern] {
		tables = identifierWithTables(tables, set)
	}
	return tables
}

// identifierWithTables is have with each table of more it lacks, in a slice of its own.
func identifierWithTables(have, more []string) []string {
	tables := slices.Clone(have)
	for _, table := range more {
		if !slices.Contains(tables, table) {
			tables = append(tables, table)
		}
	}
	return tables
}

// identifierWritingBuilders is, by entry ID, the tables registerIdentifierWritingBuilder adds to
// each request of the entry's builder.
var identifierWritingBuilders = map[string][]string{}

// registerIdentifierWritingBuilder registers build as registerIdentifierEntryBuilder does, with its
// ordinary, LF and CRLF forms first (identifierCleanFormsFirst), adding to each request's
// ExtraTables the tables its route's writers write (identifierRouteWrites).
func registerIdentifierWritingBuilder(id string, key identifierEntryKey, forms []string, build identifierEntryBuilder) {
	writes := identifierRouteWrites(key.Method, key.Pattern)
	identifierWritingBuilders[id] = writes
	registerIdentifierEntryBuilder(id, key, identifierCleanFormsFirst(forms), identifierAddingTables(build, writes))
}

// identifierCleanFormsFirst is forms with the ordinary and line-ending forms first, each group in
// its own order. B accepts a lone-CR form that H refuses, so one run before them could leave B's
// stack holding state the whole stack shares (a word a Define recorded, a session's graph node, a
// person's agent pin, a content-addressed text tree or stored file, the delivery settings row, the
// GitHub App installation token its process caches) that H's stack lacks, and B's answer to a
// clean form, which the B-to-H comparison reads, would then differ from H's by that history alone.
func identifierCleanFormsFirst(forms []string) []string {
	var clean, rest []string
	for _, form := range forms {
		if identifierCleanForm(form) {
			clean = append(clean, form)
		} else {
			rest = append(rest, form)
		}
	}
	return append(clean, rest...)
}

// identifierCleanForm reports whether form is the ordinary form or a line-ending form, the forms
// with no lone CR.
func identifierCleanForm(form string) bool {
	return form == "ordinary" || form == "lf" || form == "crlf"
}

// identifierAddingTables is build with each of tables added to each request's ExtraTables.
func identifierAddingTables(build identifierEntryBuilder, tables []string) identifierEntryBuilder {
	return func(t *testing.T, env *identifierCaseEnv, entry identifierInventoryEntry, form string) identifierBuiltRequest {
		req := build(t, env, entry, form)
		req.ExtraTables = identifierWithTables(req.ExtraTables, tables)
		return req
	}
}

// identifierUnwrittenTables names, for each builder whose route has writers
// (identifierRouteWriteTables), each table of theirs its registration does not add to its requests
// (added, by entry ID).
func identifierUnwrittenTables(builders map[string]registeredEntryBuilder, added map[string][]string) []string {
	var problems []string
	for _, id := range slices.Sorted(maps.Keys(builders)) {
		key := builders[id].Key
		for _, table := range identifierRouteWrites(key.Method, key.Pattern) {
			if !slices.Contains(added[id], table) {
				problems = append(problems, fmt.Sprintf("entry %s (%s %s) does not name %s, which its route's writer writes", id, key.Method, key.Pattern, table))
			}
		}
	}
	return problems
}

// TestIdentifierBuildersNameTheirWritersTables holds every registered entry builder to its route's
// writers: a builder registered without them is named with each table it leaves out, a request of
// a registered builder carries its own tables and its route's, each once, and every route the
// writers name is a route of the inventory.
func TestIdentifierBuildersNameTheirWritersTables(t *testing.T) {
	t.Parallel()
	idRefRegistryMu.Lock()
	builders := maps.Clone(idRefEntryBuilders)
	idRefRegistryMu.Unlock()
	for _, problem := range identifierUnwrittenTables(builders, identifierWritingBuilders) {
		t.Error(problem)
	}

	const id = "r01-delete-api-v1-comments-id-actor-id"
	writes := identifierRouteWrites(http.MethodDelete, "/api/v1/comments/{id}")
	omitted := map[string]registeredEntryBuilder{id: {ID: id, Key: identifierEntryKey{Method: http.MethodDelete, Pattern: "/api/v1/comments/{id}"}}}
	added := map[string][]string{id: slices.DeleteFunc(slices.Clone(writes), func(table string) bool { return table == "embedding_window_states" })}
	if got := identifierUnwrittenTables(omitted, added); len(got) != 1 || !strings.Contains(got[0], id) || !strings.Contains(got[0], "embedding_window_states") {
		t.Errorf("a builder that leaves out a table its writer writes must be named with the entry and the table, got %q", got)
	}
	if got := identifierUnwrittenTables(omitted, map[string][]string{id: writes}); len(got) != 0 {
		t.Errorf("a builder that names every table its writer writes must pass, got %q", got)
	}

	build := identifierAddingTables(func(*testing.T, *identifierCaseEnv, identifierInventoryEntry, string) identifierBuiltRequest {
		return identifierBuiltRequest{ExtraTables: []string{"comment_blocks", "messages"}}
	}, writes)
	req := build(t, nil, identifierInventoryEntry{}, "ordinary")
	for _, table := range append([]string{"messages"}, writes...) {
		if n := len(slices.DeleteFunc(slices.Clone(req.ExtraTables), func(have string) bool { return have != table })); n != 1 {
			t.Errorf("a registered builder's request names %s %d times, want once: %q", table, n, req.ExtraTables)
		}
	}

	routes := map[string]bool{}
	for _, entry := range actorRowLoadInventory() {
		routes[entry.Method+" "+entry.Pattern] = true
	}
	for _, route := range slices.Sorted(maps.Keys(identifierRouteWriteTables)) {
		if !routes[route] {
			t.Errorf("identifierRouteWriteTables names %s, which no inventory entry serves", route)
		}
	}
}

// identifierFileVersionRoutes are the routes whose every version is a file: an agent's
// conversation holds files and images alone, and its upload refuses a markdown document
// (api/route_api_v1_agents_{session_id}_artifacts+post.go:16-17 and
// route_api_v2_agents_{session_id}_artifacts+post.go:14-17 at B ccd91893), so no insert of theirs
// writes a form row (identifierVersionFormWrites).
var identifierFileVersionRoutes = []string{"POST /api/v1/agents/{session_id}/artifacts", "POST /api/v2/agents/{session_id}/artifacts"}

// identifierUnformedVersionRoutes names each route of writes whose tables hold a document's version
// count, which every insert and delete of a version moves, without the form table each document
// version's insert and delete writes beside it, the routes whose versions are files apart.
func identifierUnformedVersionRoutes(writes map[string][][]string) []string {
	var problems []string
	for _, route := range slices.Sorted(maps.Keys(writes)) {
		var tables []string
		for _, set := range writes[route] {
			tables = identifierWithTables(tables, set)
		}
		if slices.Contains(tables, "artifact_version_counts") && !slices.Contains(tables, "artifact_version_forms") && !slices.Contains(identifierFileVersionRoutes, route) {
			problems = append(problems, route+" writes versions and does not name artifact_version_forms")
		}
	}
	return problems
}

// TestIdentifierVersionWritersNameTheFormTable holds every route that writes a document version to
// the form table its insert or delete writes beside the version (identifierVersionFormWrites), with
// a must-fail control for a version route and for an issue's create that leave it out.
func TestIdentifierVersionWritersNameTheFormTable(t *testing.T) {
	t.Parallel()
	for _, problem := range identifierUnformedVersionRoutes(identifierRouteWriteTables) {
		t.Error(problem)
	}
	withoutForms := func(set []string) []string {
		return slices.DeleteFunc(slices.Clone(set), func(table string) bool { return table == "artifact_version_forms" })
	}
	for route, sets := range map[string][][]string{
		"POST /api/v1/artifacts/{id}/versions": {identifierDocumentVersionWrites, identifierVersionCountWrites, identifierSessionIssueWrites},
		"POST /api/v1/issues":                  {withoutForms(identifierIssueCreateTables), identifierTaskProgressWrites},
	} {
		unformed := maps.Clone(identifierRouteWriteTables)
		unformed[route] = sets
		got := identifierUnformedVersionRoutes(unformed)
		if len(got) != 1 || got[0] != route+" writes versions and does not name artifact_version_forms" {
			t.Errorf("%s without the form table must fail naming it alone, got %q", route, got)
			continue
		}
		t.Logf("must-fail control %s", got[0])
	}
}

// TestIdentifierBuildersRunCleanFormsFirst holds every registered entry builder to running each of
// its ordinary, LF and CRLF forms before each of its lone-CR forms (identifierCleanFormsFirst).
func TestIdentifierBuildersRunCleanFormsFirst(t *testing.T) {
	t.Parallel()
	idRefRegistryMu.Lock()
	builders := maps.Clone(idRefEntryBuilders)
	idRefRegistryMu.Unlock()
	if len(builders) == 0 {
		t.Fatal("no entry builder is registered")
	}
	for _, id := range slices.Sorted(maps.Keys(builders)) {
		forms := builders[id].Forms
		loneCR := slices.IndexFunc(forms, func(form string) bool { return !identifierCleanForm(form) })
		if loneCR >= 0 && slices.ContainsFunc(forms[loneCR:], identifierCleanForm) {
			t.Errorf("entry %s runs its forms as %v: its lone-CR form %s runs before a clean form", id, forms, forms[loneCR])
		}
	}
}

func buildIssueLabelsCreateV1(t *testing.T, env *identifierCaseEnv, entry identifierInventoryEntry, form string) identifierBuiltRequest {
	t.Helper()
	const (
		leftTok  = "LBLCRLEFTA"
		rightTok = "LBLCRRIGHTB"
		// The ordinary, LF and CRLF labels carry tokens no lone-CR label shares, which each
		// enforcement build's stop scans its stderr for.
		controlLeft  = "LBLOKLEFTA"
		controlRight = "LBLOKRIGHTB"
	)

	// Isolate each (entry, form, seq) into its own deterministic project so repeated ordinary
	// creates on one stack never collide with the near-copy duplicate gate while B and H keep
	// identical issue keys.
	project := identifierLabelCreateProjectKey(entry.ID, form, env.Seq)
	env.Stack.ensureSeedProject(t, project)

	var label string
	var sideTokens []identifierSideTokenPair
	expectWarn := false
	idemKey := ""

	switch form {
	case "leading":
		label = "\r" + leftTok + "-" + rightTok
		sideTokens = []identifierSideTokenPair{{FieldID: "labels[]", Left: leftTok, Right: rightTok}}
		expectWarn = true
	case "interior":
		label = leftTok + "\r" + rightTok
		sideTokens = []identifierSideTokenPair{{FieldID: "labels[]", Left: leftTok, Right: rightTok}}
		expectWarn = true
	case "trailing":
		label = leftTok + "-" + rightTok + "\r"
		sideTokens = []identifierSideTokenPair{{FieldID: "labels[]", Left: leftTok, Right: rightTok}}
		expectWarn = true
	case "only":
		label = "\r"
		expectWarn = true
		idemKey = fmt.Sprintf("idref-labels-v1-only-%d", env.Seq)
	case "ordinary":
		label = controlLeft + "-clean-" + controlRight
	case "lf":
		label = controlLeft + "\n" + controlRight
	case "crlf":
		label = controlLeft + "\r\n" + controlRight
	default:
		t.Fatalf("buildIssueLabelsCreateV1: unsupported form %q", form)
	}

	payload, err := json.Marshal(map[string]any{
		"project": project,
		"title":   fmt.Sprintf("Identifier label create %s %d", form, env.Seq),
		"labels":  []string{label},
		"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	if err != nil {
		t.Fatal(err)
	}

	req := identifierBuiltRequest{
		Method:               http.MethodPost,
		Path:                 "/api/v1/issues",
		Body:                 string(payload),
		Credential:           credPersonalPerson,
		IdempotencyKey:       idemKey,
		SideTokens:           sideTokens,
		ExtraTables:          []string{"issues", "artifacts", "near_copy_checks"},
		ExpectWarning:        expectWarn,
		ExpectedWarningRoute: "POST /api/v1/issues",
		ExpectedWarningField: "labels",
		IDPaths: map[string]string{
			"$.primary_artifact_id": "artifacts.id",
		},
		TimestampPaths: map[string]identifierTimestampBinding{
			"$.created_at": {SourceColumn: "issues.created_at"},
			"$.updated_at": {SourceColumn: "issues.updated_at"},
		},
	}

	switch form {
	case "leading", "interior", "trailing":
		wantStored := strings.TrimSpace(label)
		req.AfterWarningWrite = func(t *testing.T, stack *identifierRoleStack, ans httpAnswer) {
			t.Helper()
			var created struct {
				Key    string   `json:"key"`
				Labels []string `json:"labels"`
			}
			if err := json.Unmarshal(ans.body, &created); err != nil {
				t.Fatalf("decode W created issue: %v", err)
			}
			if created.Key == "" {
				t.Fatalf("W created issue missing key: %s", string(ans.body))
			}
			if !slices.Contains(created.Labels, wantStored) {
				t.Fatalf("W response did not retain expected label for form %s", form)
			}
			var stored []string
			if err := stack.Pool.QueryRow(context.Background(), `SELECT labels FROM issues WHERE key = $1`, created.Key).Scan(&stored); err != nil {
				t.Fatalf("query W stored labels for %s: %v", created.Key, err)
			}
			if !slices.Contains(stored, wantStored) {
				t.Fatalf("W database did not store expected label for %s (%s)", created.Key, form)
			}
		}

	case "ordinary", "lf", "crlf":
		req.AfterComparison = func(t testing.TB, built *identifierBuiltRequest, leftStack, rightStack *identifierRoleStack, leftAns, rightAns httpAnswer, binder *identifierIDBinder) {
			t.Helper()
			type createdResp struct {
				Key               string `json:"key"`
				PrimaryArtifactID string `json:"primary_artifact_id"`
				WriteRecipients   struct {
					EventIDs []int64 `json:"event_ids"`
				} `json:"write_recipients"`
			}
			var l, r createdResp
			if err := json.Unmarshal(leftAns.body, &l); err != nil {
				t.Fatalf("decode B created issue: %v", err)
			}
			if err := json.Unmarshal(rightAns.body, &r); err != nil {
				t.Fatalf("decode H created issue: %v", err)
			}

			var lArtID, rArtID string
			if err := leftStack.Pool.QueryRow(context.Background(), `SELECT id::text FROM artifacts WHERE issue_key = $1 AND is_primary = true`, l.Key).Scan(&lArtID); err != nil {
				t.Fatalf("verify B primary artifact for %s: %v", l.Key, err)
			}
			if err := rightStack.Pool.QueryRow(context.Background(), `SELECT id::text FROM artifacts WHERE issue_key = $1 AND is_primary = true`, r.Key).Scan(&rArtID); err != nil {
				t.Fatalf("verify H primary artifact for %s: %v", r.Key, err)
			}
			if lArtID != l.PrimaryArtifactID || rArtID != r.PrimaryArtifactID {
				t.Fatalf("returned primary_artifact_id does not match DB row")
			}
			if err := binder.BindPair(l.PrimaryArtifactID, r.PrimaryArtifactID, "artifacts.id"); err != nil {
				t.Fatal(err)
			}

			var lCreated, lUpdated, rCreated, rUpdated time.Time
			if err := leftStack.Pool.QueryRow(context.Background(), `SELECT created_at, updated_at FROM issues WHERE key = $1`, l.Key).Scan(&lCreated, &lUpdated); err != nil {
				t.Fatalf("query B timestamps for %s: %v", l.Key, err)
			}
			if err := rightStack.Pool.QueryRow(context.Background(), `SELECT created_at, updated_at FROM issues WHERE key = $1`, r.Key).Scan(&rCreated, &rUpdated); err != nil {
				t.Fatalf("query H timestamps for %s: %v", r.Key, err)
			}
			built.TimestampPaths["$.created_at"] = identifierTimestampBinding{
				SourceColumn:  "issues.created_at",
				LeftExpected:  lCreated,
				RightExpected: rCreated,
			}
			built.TimestampPaths["$.updated_at"] = identifierTimestampBinding{
				SourceColumn:  "issues.updated_at",
				LeftExpected:  lUpdated,
				RightExpected: rUpdated,
			}
		}
	}

	return req
}

func identifierLabelCreateProjectKey(entryID, form string, seq int64) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%d", entryID, form, seq)))
	return "LB" + strings.ToUpper(hex.EncodeToString(sum[:4]))
}
