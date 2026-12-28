// # Lock waits
//
// Each statement whose only work is to take a lock (a row lock, a table lock or an advisory lock)
// lifts only the session's default statement_timeout, for that statement alone. It keeps a bound
// that its transaction set of its own, and gives the bound in force before it back after it
// (store.LiftDefaultStatementTimeout, store.QueueLiftDefaultStatementTimeout, store.ExecLockWait,
// store.ExecLockWaitTag, store.QueueLockWait, store.WriteBatch.QueueLockWait). The holder may
// rightly hold the lock past the default: a block-index pass over a large document holds its
// owner's lock for tens of seconds.
//
// Each connection that a Dispatch pool or store.ConnConfig opens records its session's default
// statement_timeout once, in dispatch.default_statement_timeout, when it connects. The lift compares
// current_setting('statement_timeout') with that recorded value in the same statement, without
// reading pg_settings. It falls back to pg_settings (setting = reset_val) only where the recorded
// value is absent, such as after discard all or reset all. So a transaction that set a bound of its
// own keeps that bound on its lock waits too. For example, the Inbox's mark-all, dismissal and marks
// transactions bound every statement at 10 s (boundInboxStatements), because they hold owners'
// locks in shared mode. A document settlement's and the block-index reconciliation's waits for
// their document's locks end at their transaction's 150 s (wholeVersionStatementTimeout), more
// than three times the longest hold of a document's owner lock measured, 44 s, by a block-index
// pass.
//
// The wait still ends when the request's context ends, and under any lock_timeout in force. The
// statements after it run under the bound in force before it. Each helper waits this way for every
// caller: a request writer, a background pass and a boot path alike. These waits use the helpers:
//
//   - The owner lock (store.LockOwner, LockOwners, LockOwnersShared, LockOwnerAndRead,
//     LockOwnersAndRead and QueueLockOwner), and so docs' lockArtifactOwner and api's
//     lockIssueOwners. A try (TryLockOwners) waits for nothing.
//   - The decision step's boot lock (docs/decision_step.go), a room's append lock
//     (docs/room_appends.go) and lockRoom's waiting room lock (docs/persistence.go, for
//     withRoomLock writers and a failed room's eviction through passRoomLock or writeCompaction),
//     all session-level.
//   - In docs: a document's room (lockDocumentRoom), a project's documents (LockProjectArtifacts), a
//     project's copied asks (lockProjectCopies), a document's conditional edit queue
//     (lockConditionalEditQueue) and a settlement's take of the document's revision fence row
//     (lockSettlementFence).
//   - In api: a conversation's artifacts, a project's and the deployment's issue dependencies, a
//     root's spec terms, a person's marks, the row of the message a delivery is accepted on
//     (lockDeliveredMessage), the rows of the messages a stop withdraws (lockWithdrawnMessages),
//     the row of the parent a reply names a block of (queueReplyParentMessageLock), the root of
//     the Agent thread a person's own reply marks read (queueOwnAgentReplyRootLock), a session's
//     moves (lockSessionMoves), a project's proven-sessions setting, exclusive for its writers and
//     shared for status and parent writes (lockProvenSessions, lockProvenSessionsShared), and the
//     row of the attempt the delivery relay checks its claim on, a message's (lockMessageAttemptTx)
//     or a mention's (lockCommentAttemptTx). Also the Inbox's rows,
//     under its own 10 s: the Agent threads' roots (lockInboxAgentRoots), the caller's dismissals of
//     them (lockInboxAgentThreads) and the caller's threads (lockInboxThreads).
//   - In boardrank: a project's board rank (Lock) and a contended rank key a move waits for alone
//     (WaitKey's lockKey).
//   - In access: a group's name, the Slack channels and an owner's groups. Also a person's
//     machine-login approvals (store.LockMachineLoginApprovals) and the per-person session-owner
//     locks of accessrule.RecordReachedProjects.
//   - In delivery: a program's deploys, the session groups, the change log's lock, a merged head's
//     kept CI runs (lockMergedHeadCI), the heads of the stored pull requests a pass writes
//     (lockStoredPullRequestHeads), a pull request's facts row, which a settlement holding its
//     approval check ask holds to its commit (lockWindowFacts), a repository's merge-window
//     base, which a base move's mark holds to its commit (lockWindowBase), a commit's GitHub
//     readiness check runs (lockReadinessChecks), and a repository's readiness policy, which a
//     policy write holds exclusive and a readiness write holds shared (lockReadinessPolicy,
//     lockReadinessPolicyShared). In mergebotstore: a repository's staging starts
//     (lockStagingStarts) and a staging half's pull requests (lockStagingPullRequests). In
//     prioritystore: the priority order's rank allocation. In pushstore: the push waits' lock,
//     which the sender's comparison and a subscription write take (LockWaits), and the
//     subscription write's lock on its person's row (lockPerson).
//   - In store: the search items lock of the worker and the BM25 counts fill (lockSearchItems); the
//     share lock that fill's batch takes on the rows it writes (lockBM25CountsFillRows); the
//     snippet cache's publication (lockSnippetCachePublication); a
//     pending GitHub link's row, which a completion holds to its commit (lockPendingLink); and a
//     GitHub GraphQL lane's slot, a session-level lock on the lane's own connection
//     (Pool.TakeGraphQLSlot).
//   - In refs: an item's block state row (ItemIndexing.queueStateLock) and a document's mention rows
//     that an owe of its excerpts takes (ClearExcerpts). In graphstore: the nodes a scope fill fills
//     (lockScopeNodes), a run's interaction node (LockInteraction), the node whose pointer a
//     retarget moves (planRetarget), the lenses whose kind a write states (lockLenses) and a lens
//     kind's id (AddLensKind). In graphcensus: the backfill's document block index rows and owed
//     asks (lockBlockIndexRow, lockOwedAsks).
//   - In dashboard: the boot's publish and prune (lockAssetsShared, lockAssets). In processes: the
//     registry, which a process's registration and renewal, the dashboard prune and the live run
//     capability's read take (LockRegistry). In embedqueue: the coverage counts' lock,
//     under the counts transaction's own bound (lockCounts). In legion: the observations' lock
//     (QueueLockObservations). In legionfacts: the cursors' table lock (lockCursors). In
//     textversions: the keyword restore's cursor row lock, under the restore transaction's own 10 s
//     statement_timeout and 1 s lock_timeout (lockCursorRow). In cmd/dispatch-seed: the release
//     before's term statistics row lock (lockSearchTermTotalsBeforeSnapshots).
//   - In mergewindow: an installation's post budget (lockPostBudget). In goingrun: an instance's
//     working runs and a person's runs, which claims, creates and renewals take
//     (lockInstanceRuns, lockPersonRuns). In cievents: the rows of the check runs, check suites,
//     workflow runs, workflow jobs and commit statuses a batch applies, each in key order
//     (lockCheckRunRows, lockCheckSuiteRows, lockWorkflowRunRows, lockWorkflowJobRows,
//     lockStatusRows), the lane controls (lockLaneControls) and a repair receipt's object
//     (lockReceiptObject).
//
// A statement that takes a row lock and also does other work stays under the default: a for update
// read whose answer its caller reads, and a lock inside a larger statement, such as a with … for no
// key update ahead of the update or the delete it guards. A try (pg_try_advisory_lock, for update
// skip locked) waits for nothing. The shutdown settlement's room lock keeps its own 100 ms
// lock_timeout, the meaning vectors partition attach its own 500 ms lock_timeout
// (attachMeaningVectorPartitionInTx), the text trees' partition key its own 500 ms lock_timeout
// (withTextTreePartitionKey), their guarded drop its own 1 s lock_timeout
// (guardedDropTextTreePartition) and the write counts' triggers install its own 500 ms
// lock_timeout (store.InstallEmbeddingsWriteCountsTriggers), and a migration's lock waits run under
// pgmigrate.LockTimeout. The write phase's owner lock (store.QueueLockOwner) waits past the
// default like every lock-only statement, and returns at once where the read phase holds it.
//
// Tests hold each rule. TestTheGraphAppendRunsUnderItsOwnBoundAndGivesTheEarlierOneBack and its kind
// read each bound inside its statement's transaction. TestTheOwnerLocksWaitPastTheRolesDefault and
// its kind hold a lock wait past a role default of 200 ms. The tests of the room's append and of the
// decision step's boot read inside the wait's transaction that it runs under no statement_timeout.
// TestALockWaitKeepsATransactionsOwnBound and TestTheInboxsLockWaitsKeepItsOwnBound hold that a
// transaction's own bound still ends its lock waits.
//
// The code-rule analyzer lockwaits (internal/lint/lockwaits), which //packages/envoy:code_rules_vet
// runs, holds the server's source to this section. A statement that it reads as taking a lock that
// waits must reach Postgres through one of the helpers above, which it checks at the calls that
// carry the lock, or stand on its named list of exemptions (lockwaits.Exemptions) under an entry
// that names that statement with its reason, such as the reasons this section gives. A new lock
// that does neither fails the vet, in an exempt function as anywhere else. Each package that holds
// a helper site (lockwaits.HelperSites) declares, in a test file of its own, a test whose name ends
// in PastTheRolesDefault; the analyzer judges that in the pass that holds the package's test files,
// so review holds a helper-site package with no test file of its own to it.
//
// The analyzer reads a lock spelled in a literal, in a chain of literals, constants and
// package-level string variables, in a fmt.Sprintf, or in a chain that concatenates a local that
// its function declares once and sets only from literals or constants, once for each value the
// local can take. It also reads a statement whose only work is to call a function of the server's
// migrations whose body does nothing but take a lock that waits, such as
// public.priority_members_lock(): the analyzer reads no file but its package's Go files, so it
// reads those functions from lockwaits.LockFunctions, which
// TestTheLockFunctionsAreTheLockWaitsAnalyzersList (internal/dispatch/api/lock_wait_functions_test.go)
// holds to the migrations. It misses these forms:
//
//   - A bare lock and a name, with no mode, no table and no semicolon (or after another statement,
//     with no mode and no table): `lock issues` reads the same as English such as `lock owners`.
//   - `"lock table " + name` with no mode: it renders as `lock table` and a gap, which reads the same
//     as internal/pgmigrate's own statement-kind text `lock table`.
//   - A lock clause held in a variable that the analyzer cannot fold (one set from a call, a
//     parameter, a range variable, or +=, or passed to fmt.Sprintf), or split across calls such as
//     strings.Builder or strings.Join rather than concatenation: it renders as a gap or as separate
//     literals, because its text is known only at run time.
//   - An advisory or row lock written without select or perform (such as
//     `values (pg_advisory_xact_lock(…))` or `table t for update`), an owner_lock call whose mode is
//     not a literal 'exclusive' or 'shared', or a lock in a Go string literal broken by a SQL
//     comment: the analyzer requires select or perform beside those clauses, matches only literal
//     owner_lock modes, and does not strip SQL comments from Go strings.
//   - A lock in a file whose build constraints leave it out of the default build and of every linux
//     tag set code_rules_vet vets: no compile of the package holds that file.
//   - A lock-only function in a schema other than public or none, or with a double-quoted name or
//     a $ in its name: the migration scan reads only unquoted names in schema public or with no
//     schema.
//   - A lock-only function whose body is not dollar-quoted (such as a single-quoted body, a begin
//     atomic body or a return body), or whose language is neither plpgsql nor sql: the scan reads
//     only a dollar-quoted body in plpgsql or sql.
//   - A plpgsql or sql lock-only body with anything beside begin, end, table locks, and bare select
//     or perform calls of waiting advisory locks or known lock functions (such as a declare
//     section, a trailing return;, control flow, a row lock, or an advisory lock with a from
//     clause): the body check admits only those statements and cannot prove that a declare or
//     other statement does no work.
//   - A lock-only function whose name a later migration defines again with different argument
//     types (such as lock-only f(int) followed by non-lock-only f(text)): the scan keys functions
//     by name alone and deletes the name on the later definition.
//   - A lock-only function renamed or moved with alter function (such as alter function … rename
//     to): the scan reads only create or create or replace function statements.
//   - A procedure (create procedure and call): the scan reads only create function and select or
//     perform.
//   - A lock-only function whose body calls another lock function defined in a later statement or
//     migration: the scan reads migrations in one forward pass in version order.
//   - A lock-only function defined anywhere outside internal/dispatch/store/migrations/*.up.sql, or
//     dynamically inside a do block: the scan reads only top-level create function statements in
//     those forward migrations.
//   - A call to a lock function in any form other than one bare select f(…) or perform f(…) in
//     schema public or none (such as select * from f(), select f(); select 1, select f(), g(),
//     select pg_catalog.f(), a quoted name, or a call inside with or do): the scan checks only a
//     single bare select or perform of an unquoted name in schema public or none.
//
// The server's migrations hold one of these forms: priority_members_lock_shared()
// (20261206010100_priority_members_fields.up.sql) has a lock-only body with control flow
// (if … else). Only trigger functions call it, directly or through priority_members_trigger_lock,
// so no statement that the server's Go code sends takes its lock past the helpers. The server's code
// holds one of these forms: api/going_grant.go's goingTokenCaller takes its token row's lock clause
// as a parameter (lock, which goingGrantCallerOn sets to for share when a storing call holds the
// grant, and passes from its token case), so the analyzer does not see that row lock, and no
// lockwaits.Exemptions entry can name it. It reads its answer (the token's owner, name, scopes,
// revocation and expiry, in a materialized with) under the role's default, as the exempt row locks
// do; goingGrantCallerOn's own lock of the grant row, folded from its local, stands in
// lockwaits.Exemptions. Review, not this analyzer, holds that form and any new one to the rule.
package main
