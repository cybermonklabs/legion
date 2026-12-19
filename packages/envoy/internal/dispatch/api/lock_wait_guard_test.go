//go:build !race

// The guard is static, as lock_level_test.go's is and for the reason given there: it reads the
// module's source, so the race detector adds nothing to it.

package api

import (
	"fmt"
	"go/parser"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// lockWaitReason is why a site of lockWaitExemptions waits under the role's default
// statement_timeout, which the inventory checks as far as the statement shows it
// (lockWaitReason.problem).
type lockWaitReason string

const (
	// rowLockReadsItsAnswer is a row lock whose answer its caller reads: it selects data.
	rowLockReadsItsAnswer lockWaitReason = "a row lock whose answer its caller reads"
	// rowLockReadsWhetherARowAnswered is a row lock of a constant whose caller reads whether a row answered.
	rowLockReadsWhetherARowAnswered lockWaitReason = "a row lock whose caller reads whether a row answered"
	// lockInsideALargerStatement is a lock in a with ahead of the write or the read it guards.
	lockInsideALargerStatement lockWaitReason = "a lock inside a larger statement, ahead of the write or the read it guards"
	// lockUnderABoundOfItsOwn is a lock whose wait a lock_timeout set beside it, in its function, ends.
	lockUnderABoundOfItsOwn lockWaitReason = "a lock that keeps a bound of its own"
	// migrationLockWait is a migration's lock wait, which pgmigrate.LockTimeout bounds.
	migrationLockWait lockWaitReason = "a migration's lock wait under pgmigrate.LockTimeout"
)

// lockWaitHelperSites are the sites whose lock reaches Postgres through a lock-wait helper, keyed
// by module-relative file and then by location: a function, a package-level value, or
// value.field (lockWaitSite). Each claim is checked from the source
// (TestEveryLockOnlyStatementWaitsThroughTheLockWaitHelpers says how and how far).
var lockWaitHelperSites = map[string][]string{
	"cmd/dispatch-seed/term_statistics.go":                           {"lockSearchTermTotalsBeforeSnapshots", "searchTermTotalsLockBeforeSnapshots"},
	"internal/dispatch/access/store.go":                              {"LockGroupName", "lockSlackChannels", "roomForAGroup"},
	"internal/dispatch/api/agent_artifacts.go":                       {"lockAgentArtifacts"},
	"internal/dispatch/api/inbox_dismiss.go":                         {"inboxDismissLockAgentRoots", "inboxDismissLockAgentThreads", "lockInboxAgentRoots", "lockInboxAgentThreads"},
	"internal/dispatch/api/inbox_read.go":                            {"inboxReadLockThreads", "lockInboxThreads"},
	"internal/dispatch/api/issue_parent.go":                          {"lockDeploymentIssueDependencies", "lockProjectIssueDependencies"},
	"internal/dispatch/api/message_delivery.go":                      {"lockDeliveredMessage", "lockWithdrawnMessages"},
	"internal/dispatch/api/own_dismiss.go":                           {"ownAgentReplyLockRoot", "queueOwnAgentReplyRootLock"},
	"internal/dispatch/api/reply_blocks.go":                          {"queueReplyParentMessageLock"},
	"internal/dispatch/api/spec_terms.go":                            {"lockSpecTerms"},
	"internal/dispatch/api/state.go":                                 {"lockPersonMarks"},
	"internal/dispatch/boardrank/lock.go":                            {"Lock", "lockKey"},
	"internal/dispatch/dashboard/dashboard.go":                       {"lockAssets", "lockAssetsShared"},
	"internal/dispatch/delivery/changes.go":                          {"lockChangesStatement", "queueLockChanges"},
	"internal/dispatch/delivery/ci_merged_heads.go":                  {"lockMergedHeadCI"},
	"internal/dispatch/delivery/stored_attribution.go":               {"lockStoredPullRequestHeads"},
	"internal/dispatch/delivery/deploys.go":                          {"lockDeployProgram"},
	"internal/dispatch/delivery/groups.go":                           {"lockSessionGroups"},
	"internal/dispatch/delivery/pull_request_heads.go":               {"lockHeadLinkReadOf"},
	"internal/dispatch/delivery/window_reconcile.go":                 {"lockParkableLinkReadsOf", "lockWindowFacts", "windowFactsLock"},
	"internal/dispatch/docs/conditional_edit_queue.go":               {"conditionalEditQueueLock", "lockConditionalEditQueue"},
	"internal/dispatch/docs/copied_asks.go":                          {"lockProjectCopies", "projectCopiesLock"},
	"internal/dispatch/docs/decision_step.go":                        {"lock"},
	"internal/dispatch/docs/new_document.go":                         {"LockProjectArtifacts"},
	"internal/dispatch/docs/persistence.go":                          {"lockDocumentRoom", "lockRoom"},
	"internal/dispatch/docs/room_appends.go":                         {"appendRoomTx"},
	"internal/dispatch/docs/settlement.go":                           {"lockSettlementFence"},
	"internal/dispatch/embedqueue/counts.go":                         {"countsLock", "lockCounts"},
	"internal/dispatch/graphcensus/backfill_asks.go":                 {"askRowsLock", "lockOwedAsks"},
	"internal/dispatch/graphcensus/backfill_fence.go":                {"lockBlockIndexRow"},
	"internal/dispatch/graphstore/interaction.go":                    {"LockInteraction", "NodeRowLockSQL"},
	"internal/dispatch/graphstore/lens_catalogue.go":                 {"AddLensKind"},
	"internal/dispatch/graphstore/reasoning.go":                      {"planRetarget"},
	"internal/dispatch/graphstore/pointer_check.go":                  {"lockLenses"},
	"internal/dispatch/graphstore/scope.go":                          {"lockScopeNodes"},
	"internal/dispatch/legion/store.go":                              {"QueueLockObservations"},
	"internal/dispatch/legion/whole_read.go":                         {"lock"},
	"internal/dispatch/legionfacts/feeds.go":                         {"lockCursors"},
	"internal/dispatch/mergebot/mergebotstore/staging.go":            {"lockStagingStarts"},
	"internal/dispatch/mergebot/mergebotstore/staging_half_facts.go": {"lockStagingPullRequests"},
	"internal/dispatch/mergewindow/evaluator_state.go":               {"lockPostBudget"},
	"internal/dispatch/prioritystore/rank.go":                        {"lockRankAllocation"},
	"internal/dispatch/processes/processes.go":                       {"lockRegistry"},
	"internal/dispatch/refs/excerpts.go":                             {"ClearExcerpts"},
	"internal/dispatch/refs/item_blocks.go":                          {"queueStateLock"},
	"internal/dispatch/refs/pull_request_lock.go":                    {"PullRequestHeadLock", "PullRequestHeadsLock"},
	"internal/dispatch/store/accessrule/access_rule.go":              {"lockSessionOwnersSQL"},
	"internal/dispatch/store/cursor_fill.go":                         {"lockPriorityMembers", "lockPriorityMembersQuery"},
	"internal/dispatch/store/github_link_flow.go":                    {"lockPendingLink"},
	"internal/dispatch/store/github_snippets.go":                     {"lockSnippetCachePublication"},
	"internal/dispatch/store/machine_login_revocations.go":           {"LockMachineLoginApprovals"},
	"internal/dispatch/store/ownerlock.go": {
		"OwnerLockStatement", "OwnersLockShared", "QueueLockOwner", "ownerLock", "ownerLockExclusive",
		"ownerLockShared", "ownersLock", "ownersLockShared"},
	"internal/dispatch/store/search_items.go":   {"lockSearchItems", "lockSearchItemsQuery"},
	"internal/dispatch/textversions/restore.go": {"lockCursorRow"},
}

// lockWaitExemption is one statement of lockWaitExemptions: a fragment of its normalised text
// that names it and no other lock that waits in its location, and why it waits under the role's
// default.
type lockWaitExemption struct {
	statement string
	reason    lockWaitReason
}

// lockWaitExemptions are the statements that wait under the role's default statement_timeout on
// purpose, keyed by module-relative file and then by location, each with its reason.
var lockWaitExemptions = map[string]map[string][]lockWaitExemption{
	"internal/dispatch/access/store.go": {
		"TieSession": {{"with locked as ( select pg_advisory_xact_lock_shared(hashtext($3), hashtext($2::text)) )", lockInsideALargerStatement}}},
	"internal/dispatch/api/comment_delivery.go": {
		"answerCommentDelivery": {{"from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3 for update", rowLockReadsItsAnswer}},
		"claimCommentDeliveryAttempt": {
			{"from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3 for update", rowLockReadsItsAnswer},
			{"where comment_id = $1 and target = $2 and state = 'pending' order by attempt limit 1 for update", rowLockReadsItsAnswer},
			{"select delivery from comment_mentions where comment_id = $1 and target = $2 for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/api/going.go": {
		"appendGoingEvent": {{"where r.id = $1::uuid for key share of r", rowLockReadsItsAnswer}},
		"goingNextFrame":   {{"where r.id = $1::uuid for key share of r", rowLockReadsItsAnswer}}},
	"internal/dispatch/api/inbox_read.go": {
		"markInboxReadAgentReplies": {{"with locked as materialized ( select user_agent_reply_read.reply_id from user_agent_reply_read,", lockInsideALargerStatement}}},
	"internal/dispatch/api/issue_create.go": {
		"createIssueFrom": {{"select title, status from issues where key = $1 for share", rowLockReadsItsAnswer}}},
	"internal/dispatch/api/message_delivery.go": {
		"answerMessageDelivery": {{"from message_deliveries where message_id = $1 and attempt = $2 for update", rowLockReadsItsAnswer}},
		"recordPendingMessageDelivery": {
			{"where message_id = $1 and attempt = $2 and state = 'pending' for update", rowLockReadsItsAnswer},
			{"where message_id = $1 and state = 'pending' order by attempt limit 1 for update", rowLockReadsItsAnswer},
			{"select target from messages where id = $1 for no key update", rowLockReadsItsAnswer},
			{"select target, body, edited_at, deleted_at is not null from messages where id = $1 for no key update", rowLockReadsItsAnswer}}},
	"internal/dispatch/api/p0_scope.go": {
		"recheckPatchP0": {{"select 1 from project_controllers where project_key = $1 and session = $2 for share", rowLockReadsWhetherARowAnswered}}},
	"internal/dispatch/api/related_terms.go": {
		"refreshSearchTermStats": {{"from search_term_totals where project_key = $1 for update", rowLockReadsItsAnswer}},
		"searchTermTotalsMode":   {{"from search_term_totals where project_key = $1 for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/api/search_opened_hits.go": {
		"storeSearchOpenedHit": {{"from search_records where id = $1::uuid for key share", rowLockReadsItsAnswer}}},
	"internal/dispatch/api/state.go": {
		"pruneAgentReplies":     {{"with locked as materialized ( select user_agent_reply_read.reply_id from user_agent_reply_read,", lockInsideALargerStatement}},
		"writeUserAgentStateIn": {{"with locked as materialized ( select user_agent_reply_read.reply_id from user_agent_reply_read,", lockInsideALargerStatement}}},
	"internal/dispatch/api/suggestion_outcomes.go": {
		"judgeSuggestionPage": {{"select event_id from suggestion_outcome_cursor for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/architecture/importer.go": {
		"lockProjectSources": {{"from architecture_sources where project_key = $1 order by id for update", rowLockReadsItsAnswer}},
		"lockSourceRow":      {{"from architecture_sources where project_key = $1 and id = $2 for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/asks/settle.go": {
		"heldAnswerStatement": {{"from asks k where k.id = $1::uuid for no key update of k", rowLockReadsItsAnswer}}},
	"internal/dispatch/delivery/pull_request_heads.go": {
		"dropMoveEvents":  {{"select repo, issue_key, attribution_source, url from pull_request_heads", rowLockReadsItsAnswer}},
		"headIssueBefore": {{"select issue_key from pull_request_heads where repo = $1 and number = $2 for no key update", rowLockReadsItsAnswer}}},
	"internal/dispatch/delivery/stored_attribution.go": {
		"lockStoredPullRequests":  {{"select h.repo, h.number, h.issue_key, h.state, h.attribution_complete from pull_request_heads h", rowLockReadsItsAnswer}},
		"lockWrittenDeliveryRows": {{"select pr.repo, pr.number, pr.updated_at from delivery_pull_requests pr", rowLockReadsItsAnswer}}},
	"internal/dispatch/delivery/store.go": {
		"UpsertRunJobs": {{"with locked as materialized ( select repo, run_id, run_attempt from delivery_runs where repo = $1 and run_id = $2 for no key update )", lockInsideALargerStatement}}},
	"internal/dispatch/delivery/window_checks.go": {
		"recordWindowObservation": {{"from pull_request_window_checks where repo = $1 and number = $2 and head_sha = $3 for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/delivery/window_mergeable.go": {
		"writeMergeableTarget": {{"select updated_at < $3, head_sha from pull_request_window_facts where repo = $1 and number = $2 for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/delivery/window_reconcile.go": {
		"keepChecksFailure":       {{"select version is not distinct from $4::bigint from pull_request_window_checks", rowLockReadsItsAnswer}},
		"markUnread":              {{"select updated_at < $3 from pull_request_window_facts where repo = $1 and number = $2 for update", rowLockReadsItsAnswer}},
		"parkLinkReads":           {{"with locked as materialized ( select l.number from pull_request_link_reads l", lockInsideALargerStatement}},
		"windowChecksVersionLock": {{"select version is not distinct from $4::bigint from pull_request_window_checks", rowLockReadsItsAnswer}},
		"writePull":               {{"select updated_at < $3, (queued or queue_request is not null)", rowLockReadsItsAnswer}}},
	"internal/dispatch/docs/block_index_roll.go": {
		"markVersionedDocuments": {{"with held as ( select b.artifact_id from document_block_versions b", lockInsideALargerStatement}},
		"readEventsAfterCursor":  {{"with held as ( select b.artifact_id from document_block_versions b", lockInsideALargerStatement}}},
	"internal/dispatch/docs/decision_restore.go": {
		"readState": {{"where a.issue_key = $1 and a.kind = 'question' order by a.id for no key update", rowLockReadsItsAnswer}}},
	"internal/dispatch/docs/decision_step_catch_up.go": {
		"catchUpAsk": {{"from asks where id = $1::uuid for no key update", rowLockReadsItsAnswer}}},
	"internal/dispatch/docs/service.go": {
		"lockSettlementCursor": {{"select pg_advisory_xact_lock(hashtext($1))", lockUnderABoundOfItsOwn}}},
	"internal/dispatch/events/broker.go": {
		"lockEventOwner": {
			{"from projects where key = $1 for no key update", rowLockReadsItsAnswer},
			{"from artifacts where id = $1 and issue_key is null for no key update", rowLockReadsItsAnswer},
			{"from issues where key = $1 for no key update", rowLockReadsItsAnswer}}},
	"internal/dispatch/graphcensus/backfill_asks.go": {
		"askFollowerRowsRead":   {{"select f.ask_id::text, f.session_id, f.since from ask_followers f", rowLockReadsItsAnswer}},
		"writeAskFollowerBatch": {{"select f.ask_id::text, f.session_id, f.since from ask_followers f", rowLockReadsItsAnswer}}},
	"internal/dispatch/graphcensus/backfill_block_refs.go": {
		"HeldBlockRefRowsStatement": {{"select r.artifact_id::text, r.block_id, r.kind, r.to_kind, r.to_id from block_refs r", rowLockReadsItsAnswer}},
		"heldBlockRefRows":          {{"select r.artifact_id::text, r.block_id, r.kind, r.to_kind, r.to_id from block_refs r", rowLockReadsItsAnswer}}},
	"internal/dispatch/graphcensus/backfill_blocks.go": {
		"HeldBlockRowsStatement": {{"order by d.artifact_id, d.block_id for update of d", rowLockReadsItsAnswer}},
		"heldBlockRows":          {{"order by d.artifact_id, d.block_id for update of d", rowLockReadsItsAnswer}}},
	"internal/dispatch/graphcensus/orphans.go": {
		"StateOrphanedGone": {{"select state from graph_nodes where kind = $1 and id = $2 for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/graphstore/interaction.go": {
		"WriteRun": {{"from going_requests where id = $1::uuid for no key update", rowLockReadsItsAnswer}}},
	"internal/dispatch/legion/cursor.go": {
		"lockedCursorQuery": {{"from legion_event_cursors where project = $1 for update", rowLockReadsItsAnswer}},
		"readPosition": {
			{"select state_url from legion_settings where project = $1 for share", rowLockReadsItsAnswer},
			{"from legion_event_cursors where project = $1 for update", rowLockReadsItsAnswer}},
		"resetCursor": {{"from legion_event_cursors where project = $1 for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/legion/store.go": {
		"writeSetting": {{"select state_url from legion_settings where project = $1 for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/mergebot/mergebotstore/discard.go": {
		"DiscardStaging": {{"select discarded_at is not null,ended_at is not null from merge_bot_stagings where repo=$1 and id=$2 for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/mergebot/mergebotstore/landing.go": {
		"FailLanding": {{"select landing_failure from merge_bot_stagings where repo=$1 and id=$2 and ended_at is null for update", rowLockReadsItsAnswer}},
		"IntendMerge": {{"with authority as ( select s.repo,s.id from merge_bot_stagings s", lockInsideALargerStatement}},
		"updateMerge": {{"from merge_bot_merges where id=$1 and staging is not null for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/mergebot/mergebotstore/staging.go": {
		"StartStaging": {{"select id from merge_bot_stagings where repo=$1 and ended_at is null for update", rowLockReadsItsAnswer}},
		"transition":   {{"select ended_at from merge_bot_stagings where repo=$1 and id=$2 for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/mergebot/mergebotstore/staging_half_facts.go": {
		"RetireStagingHalf": {
			{"select halves,consumed_halves,members from merge_bot_stagings", rowLockReadsItsAnswer},
			{"select xmin::text from pull_request_heads where repo=$1 and number=$2 for share", rowLockReadsItsAnswer}}},
	"internal/dispatch/mergebot/mergebotstore/staging_halves.go": {
		"consumeStartedHalfTx": {{"select halves,consumed_halves,members from merge_bot_stagings", rowLockReadsItsAnswer}}},
	"internal/dispatch/mergebot/mergebotstore/store.go": {
		"RecordGroup": {{"select judgement from merge_bot_judgements where repo = $1 for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/mergewindow/cancel/calls.go": {
		"recordAttempt": {{"with held as ( select repo, source_guid from merge_group_cancel_events", lockInsideALargerStatement}},
		"RecordAttempt": {{"with held as ( select repo, source_guid from merge_group_cancel_events", lockInsideALargerStatement}}},
	"internal/dispatch/outbox/role_expiry.go": {
		"lockPublisherHold": {{"from duty_holds where name = $1 for share", rowLockReadsItsAnswer}}},
	"internal/dispatch/prioritystore/read.go": {
		"ReadForWrite": {{"from priority_nodes where kind = 'priority' and id = $1 and state = 'live' for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/store/cursor_fill.go": {
		"cursorQuery": {{"select cursor, done from for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/store/document_search_fill.go": {
		"fillDocumentSearchBatch":      {{"with progress as ( select artifact_id from document_search_backfill for update )", lockInsideALargerStatement}},
		"fillDocumentSearchBatchQuery": {{"with progress as ( select artifact_id from document_search_backfill for update )", lockInsideALargerStatement}}},
	"internal/dispatch/store/embedding_project_key_fill.go": {
		"fillEmbeddingProjectKeysBatch":       {{"select kind, id from embeddings_project_key_backfill for update", rowLockReadsItsAnswer}},
		"fillEmbeddingProjectKeysCursorQuery": {{"select kind, id from embeddings_project_key_backfill for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/store/github_connection_refresh.go": {
		"refreshStands": {{"select state = 'connected' and access_token is not distinct from $3 from github_connections", rowLockReadsItsAnswer}}},
	"internal/dispatch/store/github_connections.go": {
		"Unlink": {{"and state <> 'unlinked' for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/store/github_link_flow.go": {
		"CompleteLink": {{"and state = 'connected' and connection_generation = $3 for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/store/github_snippets.go": {
		"Publish": {
			{"select generation from github_repository_generations where repository = $1 for update", rowLockReadsItsAnswer},
			{"select lease_until > clock_timestamp() from github_read_claims", rowLockReadsItsAnswer},
			{"select true from github_connections where issuer = $1", rowLockReadsWhetherARowAnswered}}},
	"internal/dispatch/store/meaning_vectors_partitions.go": {
		"attachMeaningVectorPartitionInTx": {{"lock table public.meaning_vectors_default in access exclusive mode", lockUnderABoundOfItsOwn}}},
	"internal/dispatch/store/peoplestore/browser_principals.go": {
		"bindPrincipalRun": {{"select issuer, subject, run::text, signin_epoch from browser_principals", rowLockReadsItsAnswer}}},
	"internal/dispatch/store/peoplestore/people.go": {
		"EndSubject": {{"select coalesce(sub, '') from people where email = $1 for update", rowLockReadsItsAnswer}},
		"signIn":     {{"select coalesce(sub, ''), signin_epoch from people", rowLockReadsItsAnswer}}},
	"internal/dispatch/store/search_items.go": {
		"fillSearchItemsBatch":       {{"select kind, id, done from search_items_fill for update", rowLockReadsItsAnswer}},
		"fillSearchItemsCursorQuery": {{"select kind, id, done from search_items_fill for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/store/session_titles_fill.go": {
		"fillSessionTitlesBatch":       {{"select session_id from session_titles_backfill for update", rowLockReadsItsAnswer}},
		"fillSessionTitlesCursorQuery": {{"select session_id from session_titles_backfill for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/textversions/fill.go": {
		"lockCursor":      {{"from public.search_text_versions_fill where id = 1 for update", rowLockReadsItsAnswer}},
		"lockCursorQuery": {{"from public.search_text_versions_fill where id = 1 for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/workflowstore/write.go": {
		"putNode": {{"select attributes from workflow_nodes where kind = $1 and id = $2 for update", rowLockReadsItsAnswer}}},
	"internal/pgmigrate/lock.go": {
		"takeFirstLocks": {{"lock table , in share update exclusive mode", migrationLockWait}}},
}

// checkExemptions holds sites, the sites of location in f, to its entries in lockWaitExemptions:
// each site must be named by one entry (lockWaitExemption.statement), whose reason its statement
// bears out as far as it shows it (lockWaitReason.problem), and each entry must name one site. It
// answers the log's line of each site an entry names, and the problems.
func checkExemptions(f *lockWaitFile, location string, sites []lockWaitSite, entries []lockWaitExemption, lockFunctions map[string]bool) ([]string, []string) {
	var exemptions, problems []string
	named := make([]int, len(entries))
	for _, site := range sites {
		var naming []string
		var reason lockWaitReason
		for index, entry := range entries {
			if strings.Contains(site.statement, entry.statement) {
				naming = append(naming, strconv.Quote(entry.statement))
				named[index]++
				reason = entry.reason
			}
		}
		switch len(naming) {
		case 0:
			problems = append(problems, fmt.Sprintf("%s %s takes a lock that waits, outside the lock-wait helpers, and no entry of its location in lockWaitExemptions names it: %s. "+
				"Send it through store.ExecLockWait, store.QueueLockWait or WriteBatch.QueueLockWait, or add an entry that names it with its reason",
				site.file, site.location, site.statement))
		case 1:
			exemptions = append(exemptions, fmt.Sprintf("%s (%s)", site, reason))
			if problem := reason.problem(site, f.statements[location], lockFunctions); problem != "" {
				problems = append(problems, problem)
			}
		default:
			problems = append(problems, fmt.Sprintf("%s %s takes a lock that waits that %d entries of lockWaitExemptions name (%s): make each name one statement: %s",
				site.file, site.location, len(naming), strings.Join(naming, ", "), site.statement))
		}
	}
	for index, entry := range entries {
		switch {
		case named[index] == 0:
			problems = append(problems, staleExemption(f.rel, location, entry))
		case named[index] > 1:
			problems = append(problems, fmt.Sprintf("%s %s's entry %q in lockWaitExemptions names %d locks that wait there: make it name one",
				f.rel, location, entry.statement, named[index]))
		}
	}
	return exemptions, problems
}

// staleExemption is the problem of entry, an entry of location in file in lockWaitExemptions that
// names no lock that waits there.
func staleExemption(file, location string, entry lockWaitExemption) string {
	return fmt.Sprintf("%s %s is in lockWaitExemptions, but the scan finds no lock that waits there that its entry %q names: drop the entry, or name the statement the lock moved to",
		file, location, entry.statement)
}

// TestEveryLockOnlyStatementWaitsThroughTheLockWaitHelpers holds every statement of the Dispatch
// server whose only work is to take a lock to the rule that such a statement lifts only the
// session's default statement_timeout for its wait and keeps any bound its transaction set of its
// own: it reaches Postgres through a lock-wait helper (lockWaitHelperNames), or by hand, as a
// Queue after a Queue of store.LiftDefaultStatementTimeout or a
// store.QueueLiftDefaultStatementTimeout, on a connection that holds no transaction (docs'
// lockRoom and stepConn.lock).
//
// The inventory reads every non-test Go file under lockWaitScopeRoots but test support
// (inLockWaitScope), and the SQL functions of the server's migrations (lockFunctionsIn). Its sites
// are the statements the module scan finds there (sqlStatementsByFunction, each fmt.Sprintf whose
// format resolves rendered too, and each chain that concatenates a local the scan folds rendered
// once for each value the local can take) that take a lock that waits (takesALockThatWaits): an
// advisory lock but a try, the owner lock function at a level that waits, a call whose only work
// is a lock function of the migrations, a table lock with no nowait (lock table and its names,
// lock and its names with a mode, its names a gap where the source fills them at run time, or lock
// and its names that a semicolon ends; alone, after another statement of the same text, or inside
// SQL), or a row lock with no skip locked or nowait. A site is named by its file and its
// location - its function, its package-level value, or value.field for a function literal bound
// to a field of such a value (builderFields) - and stands in lockWaitHelperSites, or in
// lockWaitExemptions under an entry that names its statement by a fragment of its text, with its
// reason, or fails. Each lock of an exempt location must be named by one entry and each entry
// must name one lock there (checkExemptions), so a new lock in an exempt function fails as
// unlisted. An entry that names no site fails as stale, so a rename or a move reds, and a site in
// both lists fails.
//
// A helper site's claim is checked from the source. In a function, or a field's function
// literals, every call whose arguments carry the text of a lock that waits (argumentTexts) is a
// helper, called by its selector's name or a bare identifier, or a Queue after a lift of the
// default in the same declaration (liftsTheDefault), and each statement of the site is carried by
// such a call or returned. A statement returned makes the function a builder, as store's
// lockSessionOwnersSQL is, and every call of it in scope gives its
// answer to a helper: as an argument, or as the call a range runs over whose element goes only to
// helpers. In a package-level value that is text, every call in scope that carries the value's
// name in an argument is a helper: store.QueueLockOwner queuing ownerLock with b.Queue reds.
//
// Its reach is the module scan's and two steps more. It reads a lock spelled in a literal, in a
// chain of literals and constants, or in a Sprintf, wherever it stands, so a function that names a
// lock's constant holds that lock as a site of its own. It folds a local into a chain that
// concatenates it where the local's function declares it once, from a literal or a constant, and
// assigns it only from literals or constants (foldableLocals), as asks' heldAnswerStatement holds its
// row lock in locking. And it reads a select or a perform whose only work is a call of a function,
// in schema public or none, that the migrations define with a body that does nothing but take a
// lock that waits (lockFunctionsIn), as store's lockPriorityMembersQuery calls
// priority_members_lock. What reads a field is beyond it. A value that is not text, as store's
// ownerLockExclusive is, holds its statements in fields (ownerLockLevel{statement: ownersLock})
// that lockOwnersAt and lockOwnerRows read, and no call carries their text: the claim of such a
// site rests on review and on its package's lock-wait test, and the log says so beside it. A
// reference to a value that is no call's argument, as that field is, gives the check no call to
// hold to a helper, and passes. A helper-listed function that passes its lock in a local the scan
// does not fold, a variable that holds the whole statement for one, fails, since no call there
// carries the text.
//
// These forms of a lock are beyond the scan, each for its reason. A bare `lock` and a name, with
// no mode, no `table` and no `;` (or after another statement, with no mode and no `table`), is
// missed because `lock issues` reads the same as English such as `lock owners`. `"lock table " +
// name` with no mode renders as `lock table` and a gap, which reads the same as
// internal/pgmigrate's own statement-kind text `lock table`. A lock clause held in a variable the
// scan cannot fold (such as one set from a call, a parameter, a range variable, or `+=`, or passed
// to `fmt.Sprintf`), or split across calls such as `strings.Builder` or `strings.Join` rather than
// `+`, renders as a gap or separate literals because its text is known only at run time. An
// advisory or row lock written without `select` or `perform` (such as `values
// (pg_advisory_xact_lock(…))` or `table t for update`), an `owner_lock` call whose mode is not a
// literal `'exclusive'` or `'shared'`, or a lock in a Go string literal broken by a SQL comment is
// missed because the Go scan requires `select` or `perform` beside those clauses, matches only
// literal `owner_lock` modes, and does not strip SQL comments from Go strings. A lock-only
// function in a schema other than `public` or none, or with a double-quoted name or a `$` in its
// name, is missed because the migration scan reads only unquoted names in schema `public` or with
// no schema. A lock-only function whose body is not dollar-quoted (such as a single-quoted body, a
// `begin atomic` body, or a `return` body) or whose language is neither `plpgsql` nor `sql` is
// missed because the scan reads only a dollar-quoted body in `plpgsql` or `sql`. A `plpgsql` or
// `sql` lock-only body with anything beside `begin`, `end`, table locks, and bare `select` or
// `perform` calls of waiting advisory locks or known lock functions (such as a `declare` section,
// a trailing `return;`, control flow, a row lock, or an advisory lock with a `from` clause) is
// missed because the body check admits only those statements and cannot prove that a `declare` or
// other statement does no work. A lock-only function whose name a later migration defines again
// with different argument types (such as lock-only `f(int)` followed by non-lock-only `f(text)`)
// is missed because the scan keys functions by name alone and deletes the name on the later
// definition. A lock-only function renamed or moved with `alter function` (such as `alter function
// … rename to`) is missed because the scan reads only `create` or `create or replace function`
// statements. A procedure (`create procedure` and `call`) is missed because the scan reads only
// `create function` and `select` or `perform`. A lock-only function whose body calls another lock
// function defined in a later statement or migration is missed because the scan reads migrations
// in one forward pass in version order. A lock-only function defined anywhere outside
// `internal/dispatch/store/migrations/*.up.sql` (or dynamically inside a `do` block) is missed
// because the scan reads only top-level `create function` statements in those forward migrations.
// A call to a lock function in any form other than one bare `select f(…)` or `perform f(…)` in
// schema `public` or none (such as `select * from f()`, `select f(); select 1`, `select f(),
// g()`, `select pg_catalog.f()`, a quoted name, or a call inside `with` or `do`) is missed because
// the scan checks only a single bare `select` or `perform` of an unquoted name in schema `public`
// or none. The server's migrations hold one of these forms: priority_members_lock_shared()
// (20261206010100_priority_members_fields.up.sql) is a lock-only body with control flow (`if …
// else`), and only trigger functions call it, directly or through priority_members_trigger_lock, so
// no statement the server's Go code sends takes its lock past the helpers. The server's code holds
// none of these forms; review, not this test, holds a new one to the rule.
//
// An exemption's reason is checked as far as its statement shows it (lockWaitReason.problem): a
// row lock whose answer its caller reads selects data, neither a constant, a bare advisory lock
// nor a call of a lock function; one whose caller reads whether a row answered is a row lock of a
// constant; a lock inside a larger statement is a with; a lock that keeps a bound of its own sits
// beside a statement that sets lock_timeout; a migration's lock wait is in internal/pgmigrate.
//
// Each package directory that holds a helper site holds a test whose name ends in
// PastTheRolesDefault, which holds that package's lock waits past a short role default on a real
// database; the log names them by package.
func TestEveryLockOnlyStatementWaitsThroughTheLockWaitHelpers(t *testing.T) {
	t.Parallel()
	sources := moduleSources(t)
	constants, err := stringConstants(sources)
	if err != nil {
		t.Fatal(err)
	}
	inventory := takeLockWaitInventory(sources, constants)
	t.Logf("the inventory reads %d files", inventory.files)
	t.Logf("the lock functions of the server's migrations: %s", strings.Join(inventory.lockFunctions, ", "))
	for _, site := range inventory.helperSites {
		t.Logf("through a lock-wait helper: %s", site)
	}
	for _, site := range inventory.exemptions {
		t.Logf("exempt: %s", site)
	}
	problems := inventory.problems
	for _, dir := range inventory.helperDirs {
		tests, err := lockWaitTestsIn(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(tests) == 0 {
			problems = append(problems, fmt.Sprintf("%s holds a site of lockWaitHelperSites, and none of its _test.go files holds a test whose name ends in PastTheRolesDefault: add one that holds its lock waits past the role's default (storetest.RequireLockWaitsPastTheRolesDefault)", dir))
			continue
		}
		t.Logf("lock-wait tests of %s: %s", dir, strings.Join(tests, ", "))
	}
	if len(problems) > 0 {
		t.Errorf("the lock-wait inventory found %d problems:\n\t%s", len(problems), strings.Join(problems, "\n\t"))
	}
}

// TestTheLockWaitGuardSeesAPlantedLock plants one fault at a time in memory in the module's real
// sources - a new file, a real file parsed again with one text replaced, or a real file with one
// function left out, with a new migration beside the server's where the fault needs one - and
// requires the inventory to report a problem that names it, which it does not report over the
// real sources.
func TestTheLockWaitGuardSeesAPlantedLock(t *testing.T) {
	t.Parallel()
	sources := moduleSources(t)
	// Each fault below changes a function alone, which no package-level string constant reads, so
	// the real sources' constant map is the planted sources' too.
	constants, err := stringConstants(sources)
	if err != nil {
		t.Fatal(err)
	}
	migrations, err := sharedServerMigrations()
	if err != nil {
		t.Fatal(err)
	}
	unplanted := takeLockWaitInventoryWith(sources, constants, migrations).problems
	staleFile, staleFunction := aFunctionExemption(t, sources)
	// inWriteSetting is the sources with statement run through tx.Exec at the start of legion's
	// writeSetting, a location lockWaitExemptions names for its own row lock.
	inWriteSetting := func(t *testing.T, statement string) []moduleSource {
		return withReplacement(t, sources, "internal/dispatch/legion/store.go", "\tfor {\n\t\tvar before string\n",
			fmt.Sprintf("\t_, _ = tx.Exec(ctx, %q)\n\tfor {\n\t\tvar before string\n", statement))
	}
	for _, fault := range []struct {
		name       string
		plant      func(t *testing.T) []moduleSource
		migrations []sqlMigration
		names      []string
	}{
		{
			name: "a new advisory lock run through tx.Exec",
			plant: func(t *testing.T) []moduleSource {
				return withPlantedFile(t, sources, "plantedAdvisoryLock", `select pg_advisory_xact_lock($1)`)
			},
			names: []string{"internal/dispatch/api/planted_lock.go plantedAdvisoryLock takes a lock that waits", "select pg_advisory_xact_lock($1)"},
		},
		{
			name: "a new row lock run through tx.Exec",
			plant: func(t *testing.T) []moduleSource {
				return withPlantedFile(t, sources, "plantedRowLock", `select 1 from messages where id = $1 for no key update`)
			},
			names: []string{"internal/dispatch/api/planted_lock.go plantedRowLock takes a lock that waits", "select 1 from messages where id = $1 for no key update"},
		},
		{
			name: "a new table lock run through tx.Exec",
			plant: func(t *testing.T) []moduleSource {
				return withPlantedFile(t, sources, "plantedTableLock", `lock table issue_facts_cursor in share row exclusive mode`)
			},
			names: []string{"internal/dispatch/api/planted_lock.go plantedTableLock takes a lock that waits", "lock table issue_facts_cursor in share row exclusive mode"},
		},
		{
			name: "the write phase's owner lock queued with b.Queue",
			plant: func(t *testing.T) []moduleSource {
				return withReplacement(t, sources, "internal/dispatch/store/ownerlock.go", "b.QueueLockWait(", "b.Queue(")
			},
			names: []string{"internal/dispatch/store/ownerlock.go QueueLockOwner runs", "through b.Queue"},
		},
		{
			name: "a delivered message's lock run through tx.Exec",
			plant: func(t *testing.T) []moduleSource {
				return withReplacement(t, sources, "internal/dispatch/api/message_delivery.go",
					"return store.ExecLockWait(ctx, tx, `select 1 from messages", "return tx.Exec(ctx, `select 1 from messages")
			},
			names: []string{"internal/dispatch/api/message_delivery.go lockDeliveredMessage runs", "through tx.Exec"},
		},
		{
			name: "a call of a lock function a new migration defines, run through tx.Exec",
			plant: func(t *testing.T) []moduleSource {
				return withPlantedFile(t, sources, "plantedLockFunctionCall", `select public.planted_lock()`)
			},
			migrations: []sqlMigration{{name: "99991231235959_planted_lock.up.sql", text: `
-- planted_lock takes one advisory lock and does nothing else.
create or replace function public.planted_lock() returns void language plpgsql as $planted$
begin
  perform pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('planted'), 0); -- the lock alone
end $planted$;
`}},
			names: []string{"internal/dispatch/api/planted_lock.go plantedLockFunctionCall takes a lock that waits", "select public.planted_lock()"},
		},
		{
			name: "a call of a lock function after a nested comment and an E string in a migration, run through tx.Exec",
			plant: func(t *testing.T) []moduleSource {
				return withPlantedFile(t, sources, "plantedNestedCommentLockFunctionCall", `select public.planted_nested_lock()`)
			},
			migrations: []sqlMigration{{name: "99991231235959_planted_nested_lock.up.sql", text: `
select E'it\'s; still a string';
/* outer /* inner */ still a comment; */
create or replace function public.planted_nested_lock() returns void language plpgsql as $$
begin
  perform pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('planted-nested'), 0);
end $$;
`}},
			names: []string{"internal/dispatch/api/planted_lock.go plantedNestedCommentLockFunctionCall takes a lock that waits", "select public.planted_nested_lock()"},
		},
		{
			name: "a table lock run through tx.Exec in an exempt function",
			plant: func(t *testing.T) []moduleSource {
				return inWriteSetting(t, `lock table legion_settings in exclusive mode`)
			},
			names: []string{"internal/dispatch/legion/store.go writeSetting takes a lock that waits", "lock table legion_settings in exclusive mode"},
		},
		{
			name: "an advisory lock from a list run through tx.Exec in an exempt function",
			plant: func(t *testing.T) []moduleSource {
				return inWriteSetting(t, `select pg_advisory_xact_lock(k) from (values (1)) v(k)`)
			},
			names: []string{"internal/dispatch/legion/store.go writeSetting takes a lock that waits", "select pg_advisory_xact_lock(k) from (values (1)) v(k)"},
		},
		{
			name: "a row lock clause held in a local and run through tx.Exec",
			plant: func(t *testing.T) []moduleSource {
				return withPlantedBody(t, sources, "plantedLocalRowLock",
					"locking := \"for no key update\"\n\t_, err := tx.Exec(ctx, \"select 1 from messages where id = $1 \"+locking, id)\n\treturn err")
			},
			names: []string{"internal/dispatch/api/planted_lock.go plantedLocalRowLock takes a lock that waits", "select 1 from messages where id = $1 for no key update"},
		},
		{
			name: "an exemption's site removed",
			plant: func(t *testing.T) []moduleSource {
				return withoutFunction(t, sources, staleFile, staleFunction)
			},
			names: []string{staleFile + " " + staleFunction + " is in lockWaitExemptions, but the scan finds no lock that waits there"},
		},
	} {
		t.Run(fault.name, func(t *testing.T) {
			names := func(problem string) bool {
				return !slices.ContainsFunc(fault.names, func(name string) bool { return !strings.Contains(problem, name) })
			}
			if slices.ContainsFunc(unplanted, names) {
				t.Fatalf("the real sources already report a problem naming %q", fault.names)
			}
			problems := takeLockWaitInventoryWith(fault.plant(t), constants, append(slices.Clone(migrations), fault.migrations...)).problems
			named := slices.IndexFunc(problems, names)
			if named < 0 {
				t.Fatalf("with %s planted, the inventory reports no problem naming %q; it reports:\n\t%s",
					fault.name, fault.names, strings.Join(problems, "\n\t"))
			}
			t.Logf("the inventory names it: %s", problems[named])
		})
	}
}

// TestTheLockWaitInventoryReadsEachSpellingOfATableLock holds takesALockThatWaits to each spelling
// Postgres takes of a table lock that waits, with or without its table word and its only, its
// names a gap or a semicolon after them, alone or after another statement, and to texts that take
// no such lock: the words `lock table` alone, English that starts with lock, a lock with nowait,
// which waits for nothing, and the two spellings of a table lock beyond the scan's reach
// (TestEveryLockOnlyStatementWaitsThroughTheLockWaitHelpers).
func TestTheLockWaitInventoryReadsEachSpellingOfATableLock(t *testing.T) {
	t.Parallel()
	// rendered is the text the scan reads in expression, Go source (argumentTexts), normalised.
	rendered := func(expression string) string {
		parsed, err := parser.ParseExpr(expression)
		if err != nil {
			t.Fatal(err)
		}
		texts := argumentTexts(parsed, "api", nil, nil)
		if len(texts) != 1 {
			t.Fatalf("the scan reads %d texts in %s, want one", len(texts), expression)
		}
		return normalSQL(texts[0])
	}
	for _, row := range []struct {
		statement string
		waits     bool
	}{
		{`lock issues in share row exclusive mode`, true},
		{`lock only public.issues in access exclusive mode`, true},
		{`lock table a, b`, true},
		{`lock table issue_facts_cursor in share row exclusive mode`, true},
		{`lock "odd" in row exclusive mode`, true},
		{`lock table issues in exclusive mode;`, true},
		// internal/pgmigrate's first lock, whose list of tables the source builds at runtime.
		{`lock table , in share update exclusive mode`, true},
		{`select 1; lock table issues in share mode`, true},
		{`perform 1; lock issues in share mode`, true},
		// A table's name that fmt.Sprintf fills at run time.
		{rendered(`fmt.Sprintf("lock %s in exclusive mode", table)`), true},
		{rendered(`fmt.Sprintf("LOCK ONLY %s IN SHARE ROW EXCLUSIVE MODE", table)`), true},
		{`lock issues;`, true},
		{`lock only public.issues, b;`, true},
		{`set local statement_timeout = 0; lock table issues in share mode`, true},
		{`lock table`, false},
		{`select 1; lock table`, false},
		{`lock owners`, false},
		{`lock the room`, false},
		{`lock document room: %w`, false},
		{`lock issues in access share mode nowait`, false},
		{`lock table issues nowait`, false},
		{`select 1; lock table issues nowait`, false},
		{`select 1; lock issues in share mode nowait`, false},
		{`set local statement_timeout = 0; lock table issues nowait`, false},
		// The two spellings of a table lock beyond the scan's reach.
		{`lock issues`, false},
		{rendered(`"lock table " + name`), false},
	} {
		if waits := takesALockThatWaits(row.statement, nil); waits != row.waits {
			t.Errorf("takesALockThatWaits(%q) = %t, want %t", row.statement, waits, row.waits)
		}
	}
}
