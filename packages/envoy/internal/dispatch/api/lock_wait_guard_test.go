//go:build !race

// The guard is static, as lock_level_test.go's is and for the reason given there: it reads the
// module's source, so the race detector adds nothing to it.

package api

//ci:reads packages/envoy/**/*.go !**/*_test.go `packages/envoy/internal/dispatch/api/module_source_test.go#scanModuleSources` walks packages/envoy (infra, testdata and all) and parses every .go file it finds but the test files, for the tests that ask it for the module's sources: `packages/envoy/internal/dispatch/api/lock_level_test.go#TestNoForUpdateOnOwnerTables`, `packages/envoy/internal/dispatch/api/event_insert_guard_test.go#TestOnlyTheBrokerInsertsEvents`, `packages/envoy/internal/dispatch/api/review_order_guard_test.go#TestEveryReviewReadOrdersByReviewOrder`, `packages/envoy/internal/dispatch/api/review_write_guard_test.go#TestOnlyQueueReviewWritesReviews`, `packages/envoy/internal/dispatch/api/one_expression_guard_test.go#TestOneExpressionDecidesWhoWaitsInOneSpelling`, `packages/envoy/internal/dispatch/api/lock_wait_guard_test.go#TestEveryLockOnlyStatementWaitsThroughTheLockWaitHelpers`, `packages/envoy/internal/dispatch/api/lock_wait_guard_test.go#TestTheLockWaitGuardSeesAPlantedLock`, `packages/envoy/internal/dispatch/api/issue_route_writer_guard_test.go#TestOnlyTheIssuePatchWritesTheRoute`; that last also walks packages/envoy and reads every non-test file of it as text

import (
	"fmt"
	"go/parser"
	"slices"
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
	"cmd/dispatch-seed/term_statistics.go":                 {"lockSearchTermTotalsBeforeSnapshots", "searchTermTotalsLockBeforeSnapshots"},
	"internal/dispatch/access/store.go":                    {"LockGroupName", "lockSlackChannels", "roomForAGroup"},
	"internal/dispatch/api/agent_artifacts.go":             {"lockAgentArtifacts"},
	"internal/dispatch/api/inbox_dismiss.go":               {"inboxDismissLockAgentRoots", "inboxDismissLockAgentThreads", "lockInboxAgentRoots", "lockInboxAgentThreads"},
	"internal/dispatch/api/inbox_read.go":                  {"inboxReadLockThreads", "lockInboxThreads"},
	"internal/dispatch/api/issue_parent.go":                {"lockDeploymentIssueDependencies", "lockProjectIssueDependencies"},
	"internal/dispatch/api/issue_rank.go":                  {"lockProjectRankAllocation"},
	"internal/dispatch/api/message_delivery.go":            {"lockDeliveredMessage"},
	"internal/dispatch/api/reply_blocks.go":                {"queueReplyParentMessageLock"},
	"internal/dispatch/api/spec_terms.go":                  {"lockSpecTerms"},
	"internal/dispatch/api/state.go":                       {"lockPersonMarks"},
	"internal/dispatch/dashboard/dashboard.go":             {"lockAssets", "lockAssetsShared"},
	"internal/dispatch/delivery/changes.go":                {"lockChangesStatement", "queueLockChanges"},
	"internal/dispatch/delivery/deploys.go":                {"lockDeployRepository"},
	"internal/dispatch/delivery/groups.go":                 {"lockSessionGroups"},
	"internal/dispatch/delivery/pull_request_heads.go":     {"lockHeadLinkRead", "lockHeadLinkReadOf"},
	"internal/dispatch/delivery/window_reconcile.go":       {"lockParkableLinkReads", "lockParkableLinkReadsOf"},
	"internal/dispatch/docs/conditional_edit_queue.go":     {"conditionalEditQueueLock", "lockConditionalEditQueue"},
	"internal/dispatch/docs/copied_asks.go":                {"lockProjectCopies", "projectCopiesLock"},
	"internal/dispatch/docs/decision_step.go":              {"lock"},
	"internal/dispatch/docs/new_document.go":               {"LockProjectArtifacts"},
	"internal/dispatch/docs/persistence.go":                {"lockDocumentRoom", "lockRoom"},
	"internal/dispatch/docs/room_appends.go":               {"appendRoomTx"},
	"internal/dispatch/docs/settlement.go":                 {"lockSettlementFence"},
	"internal/dispatch/embedqueue/counts.go":               {"countsLock", "lockCounts"},
	"internal/dispatch/graphcensus/backfill_asks.go":       {"askRowsLock", "lockOwedAsks"},
	"internal/dispatch/graphcensus/backfill_fence.go":      {"lockBlockIndexRow"},
	"internal/dispatch/graphstore/scope.go":                {"lockScopeNodes"},
	"internal/dispatch/legion/store.go":                    {"QueueLockObservations"},
	"internal/dispatch/legionfacts/feeds.go":               {"lockCursors"},
	"internal/dispatch/mergewindow/evaluator_state.go":     {"lockPostBudget"},
	"internal/dispatch/prioritystore/rank.go":              {"lockRankAllocation"},
	"internal/dispatch/processes/processes.go":             {"lockRegistry"},
	"internal/dispatch/refs/item_blocks.go":                {"queueStateLock"},
	"internal/dispatch/store/access_rule.go":               {"lockSessionOwnersSQL"},
	"internal/dispatch/store/machine_login_revocations.go": {"LockMachineLoginApprovals"},
	"internal/dispatch/store/ownerlock.go": {
		"OwnerLockStatement", "OwnersLockShared", "QueueLockOwner", "ownerLock", "ownerLockExclusive",
		"ownerLockShared", "ownersLock", "ownersLockShared"},
	"internal/dispatch/store/repo_rename_pass.go": {"lockRepoRenamePass", "repoRenameLines.lockRows"},
	"internal/dispatch/store/search_items.go":     {"lockSearchItems", "lockSearchItemsQuery"},
}

// lockWaitExemptions are the sites that wait under the role's default statement_timeout on
// purpose, keyed by module-relative file and then by location, each with its reason.
var lockWaitExemptions = map[string]map[string]lockWaitReason{
	"internal/dispatch/access/store.go": {"TieSession": lockInsideALargerStatement},
	"internal/dispatch/api/comment_delivery.go": {
		"answerCommentDelivery":       rowLockReadsItsAnswer,
		"claimCommentDeliveryAttempt": rowLockReadsItsAnswer},
	"internal/dispatch/api/inbox_read.go":   {"markInboxReadAgentReplies": lockInsideALargerStatement},
	"internal/dispatch/api/issue_create.go": {"createIssueFrom": rowLockReadsItsAnswer},
	"internal/dispatch/api/message_delivery.go": {
		"answerMessageDelivery":        rowLockReadsItsAnswer,
		"recordPendingMessageDelivery": rowLockReadsItsAnswer},
	"internal/dispatch/api/p0_scope.go": {"recheckPatchP0": rowLockReadsWhetherARowAnswered},
	"internal/dispatch/api/related_terms.go": {
		"refreshSearchTermStats": rowLockReadsItsAnswer,
		"searchTermTotalsMode":   rowLockReadsItsAnswer},
	"internal/dispatch/api/search_opened_hits.go": {"storeSearchOpenedHit": rowLockReadsItsAnswer},
	"internal/dispatch/api/state.go": {
		"pruneAgentReplies":     lockInsideALargerStatement,
		"writeUserAgentStateIn": lockInsideALargerStatement},
	"internal/dispatch/api/suggestion_outcomes.go": {"judgeSuggestionPage": rowLockReadsItsAnswer},
	"internal/dispatch/architecture/importer.go": {
		"lockProjectSources": rowLockReadsItsAnswer,
		"lockSourceRow":      rowLockReadsItsAnswer},
	"internal/dispatch/delivery/pull_request_heads.go": {"headIssueBefore": rowLockReadsItsAnswer},
	"internal/dispatch/delivery/store.go":              {"UpsertRunJobs": lockInsideALargerStatement},
	"internal/dispatch/delivery/window_checks.go":      {"recordWindowObservation": rowLockReadsItsAnswer},
	"internal/dispatch/delivery/window_reconcile.go": {
		"markUnread":    rowLockReadsItsAnswer,
		"parkLinkReads": lockInsideALargerStatement,
		"writePull":     rowLockReadsItsAnswer},
	"internal/dispatch/docs/block_index_roll.go": {
		"markVersionedDocuments": lockInsideALargerStatement,
		"readEventsAfterCursor":  lockInsideALargerStatement},
	"internal/dispatch/docs/decision_step.go": {"catchUpAsk": rowLockReadsItsAnswer},
	"internal/dispatch/docs/service.go":       {"lockSettlementCursor": lockUnderABoundOfItsOwn},
	"internal/dispatch/events/broker.go":      {"lockEventOwner": rowLockReadsItsAnswer},
	"internal/dispatch/graphcensus/backfill_asks.go": {
		"askFollowerRowsRead":   rowLockReadsItsAnswer,
		"writeAskFollowerBatch": rowLockReadsItsAnswer},
	"internal/dispatch/graphcensus/backfill_block_refs.go": {
		"HeldBlockRefRowsStatement": rowLockReadsItsAnswer,
		"heldBlockRefRows":          rowLockReadsItsAnswer},
	"internal/dispatch/graphcensus/backfill_blocks.go": {
		"HeldBlockRowsStatement": rowLockReadsItsAnswer,
		"heldBlockRows":          rowLockReadsItsAnswer},
	"internal/dispatch/graphcensus/orphans.go": {"StateOrphanedGone": rowLockReadsItsAnswer},
	"internal/dispatch/legion/cursor.go":       {"resetCursor": rowLockReadsItsAnswer},
	"internal/dispatch/legion/store.go":        {"writeSetting": rowLockReadsItsAnswer},
	"internal/dispatch/outbox/role_expiry.go":  {"lockPublisherHold": rowLockReadsItsAnswer},
	"internal/dispatch/prioritystore/read.go":  {"ReadForWrite": rowLockReadsItsAnswer},
	"internal/dispatch/store/document_search_fill.go": {
		"fillDocumentSearchBatch":      lockInsideALargerStatement,
		"fillDocumentSearchBatchQuery": lockInsideALargerStatement},
	"internal/dispatch/store/embedding_project_key_fill.go": {
		"fillEmbeddingProjectKeysBatch":       rowLockReadsItsAnswer,
		"fillEmbeddingProjectKeysCursorQuery": rowLockReadsItsAnswer},
	"internal/dispatch/store/people.go": {
		"EndSubject":    rowLockReadsItsAnswer,
		"SignInSubject": rowLockReadsItsAnswer},
	"internal/dispatch/store/repo_rename_pass.go": {"repoRenameLines.hold": rowLockReadsItsAnswer},
	"internal/dispatch/store/search_items.go": {
		"fillSearchItemsBatch":       rowLockReadsItsAnswer,
		"fillSearchItemsCursorQuery": rowLockReadsItsAnswer},
	"internal/dispatch/store/session_titles_fill.go": {
		"fillSessionTitlesBatch":       rowLockReadsItsAnswer,
		"fillSessionTitlesCursorQuery": rowLockReadsItsAnswer},
	"internal/dispatch/textversions/fill.go": {
		"lockCursor":      rowLockReadsItsAnswer,
		"lockCursorQuery": rowLockReadsItsAnswer},
	"internal/dispatch/workflowstore/write.go": {"putNode": rowLockReadsItsAnswer},
	"internal/pgmigrate/lock.go":               {"takeFirstLocks": migrationLockWait},
}

// TestEveryLockOnlyStatementWaitsThroughTheLockWaitHelpers holds every statement of the Dispatch
// server whose only work is to take a lock to the rule that such a statement lifts only the
// session's default statement_timeout for its wait and keeps any bound its transaction set of its
// own: it reaches Postgres through a lock-wait helper (store.ExecLockWait, store.QueueLockWait,
// WriteBatch.QueueLockWait), or by hand, as a Queue after a Queue of
// store.LiftDefaultStatementTimeout or a store.QueueLiftDefaultStatementTimeout, on a connection
// that holds no transaction (docs' lockRoom and stepConn.lock).
//
// The inventory reads every non-test Go file under lockWaitScopeRoots but test support
// (inLockWaitScope). Its sites are the statements the module scan finds there
// (sqlStatementsByFunction, each fmt.Sprintf whose format resolves rendered too) that take a lock
// that waits (takesALockThatWaits): an advisory lock but a try, the owner lock function at a level
// that waits, a table lock with no nowait (lock table and its names, lock and its names with a
// mode, its names a gap where the source fills them at run time, or lock and its names that a
// semicolon ends; alone, after another statement of the same text, or inside SQL), or a row lock
// with no skip locked or nowait. A site is named by its file and its location - its function, its
// package-level value, or value.field for a function literal bound to a field of such a value
// (builderFields) - and stands in lockWaitHelperSites or in lockWaitExemptions with its reason, or
// fails. An entry that names no site fails as stale, so a rename or a move reds, and a site in
// both lists fails.
//
// A helper site's claim is checked from the source. In a function, or a field's function
// literals, every call whose arguments carry the text of a lock that waits (argumentText) is a
// helper, called by its selector's name or a bare identifier, or a Queue after a lift of the
// default in the same declaration (liftsTheDefault), and each statement of the site is carried by
// such a call or returned. A statement returned makes the function a builder, as store's
// lockSessionOwnersSQL and repoRenameLines' lockRows are, and every call of it in scope gives its
// answer to a helper: as an argument, or as the call a range runs over whose element goes only to
// helpers. In a package-level value that is text, every call in scope that carries the value's
// name in an argument is a helper: store.QueueLockOwner queuing ownerLock with b.Queue reds.
//
// Its reach is the module scan's: a lock spelled in a literal, in a chain of literals and
// constants, or in a Sprintf, wherever it stands, so a function that names a lock's constant holds
// that lock as a site of its own. What reads a field is beyond it. A value that is not text, as
// store's ownerLockExclusive is, holds its statements in fields (ownerLockLevel{statement:
// ownersLock}) that lockOwnersAt and lockOwnerRows read, and no call carries their text: the claim
// of such a site rests on review and on its package's lock-wait test, and the log says so beside
// it. A reference to a value that is no call's argument, as that field is, gives the check no call
// to hold to a helper, and passes. A helper-listed function that runs its lock from a local
// variable fails, since no call there carries the text. Two spellings of a table lock with no mode
// are beyond it too, and the server's code spells neither: a bare lock and a name, with no table
// word and no semicolon (`lock issues`), reads the same as English such as `lock owners`; and
// "lock table " + name renders as `lock table` and a gap, which reads the same as
// internal/pgmigrate's own statement-kind text `lock table`. A statement spelled so goes through
// a lock-wait helper all the same, though the inventory does not name it.
//
// An exemption's reason is checked as far as its statement shows it (lockWaitReason.problem): a
// row lock whose answer its caller reads selects data, neither a constant nor a bare advisory
// lock; one whose caller reads whether a row answered is a row lock of a constant; a lock inside a
// larger statement is a with; a lock that keeps a bound of its own sits beside a statement that
// sets lock_timeout; a migration's lock wait is in internal/pgmigrate.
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
// function left out - and requires the inventory to report a problem that names it, which it does
// not report over the real sources.
func TestTheLockWaitGuardSeesAPlantedLock(t *testing.T) {
	t.Parallel()
	sources := moduleSources(t)
	// Each fault below changes a function alone, which no package-level string constant reads, so
	// the real sources' constant map is the planted sources' too.
	constants, err := stringConstants(sources)
	if err != nil {
		t.Fatal(err)
	}
	unplanted := takeLockWaitInventory(sources, constants).problems
	staleFile, staleFunction := aFunctionExemption(t, sources)
	for _, fault := range []struct {
		name  string
		plant func(t *testing.T) []moduleSource
		names []string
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
			problems := takeLockWaitInventory(fault.plant(t), constants).problems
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
// which waits for nothing, and the two spellings beyond the scan's reach
// (TestEveryLockOnlyStatementWaitsThroughTheLockWaitHelpers).
func TestTheLockWaitInventoryReadsEachSpellingOfATableLock(t *testing.T) {
	t.Parallel()
	// rendered is the text the scan reads in expression, Go source (argumentText), normalised.
	rendered := func(expression string) string {
		parsed, err := parser.ParseExpr(expression)
		if err != nil {
			t.Fatal(err)
		}
		text, ok := argumentText(parsed, "api", nil)
		if !ok {
			t.Fatalf("the scan reads no text in %s", expression)
		}
		return normalSQL(text)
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
		// The two spellings beyond the scan's reach.
		{`lock issues`, false},
		{rendered(`"lock table " + name`), false},
	} {
		if waits := takesALockThatWaits(row.statement); waits != row.waits {
			t.Errorf("takesALockThatWaits(%q) = %t, want %t", row.statement, waits, row.waits)
		}
	}
}
