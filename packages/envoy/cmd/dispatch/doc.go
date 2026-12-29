// Command dispatch serves the Dispatch dashboard and API, signs people in through a Cognito
// sign-in pool or with Google directly, and reads GitHub for the web app as the GitHub App.
//
// # What counts as a GitHub read failure
//
// The GitHub client and the loop can each report a failure.
//
// The client notes a failure for a request that no caller can take as data. The REST send and
// GraphQL paths share this rule.
//
// Client failures include a transport error, a timeout at githubapp.RequestTimeout while the caller
// is still running, a body the client cannot read, and a body over the size limit.
// HTTP 401, 408, 5xx and rate limits also count as client failures.
//
// A rate limit can be HTTP 429, HTTP 403 with limit evidence, a GraphQL rate-limit response, or a
// stored github_rate_limits entry that prevents the request.
//
// Other 403 responses and 404, 409 or 422 are not client-level failures. The loop decides whether
// each is part of its data or a failed read.
//
// The client does not record a failure when the caller’s context has ended, either at the pass
// deadline or because the process shuts down.
//
// Most client causes name the method and URL.
// A stored rate limit instead names its scope and record time.
// The client uses these forms:
//
//   - HTTP 401, 408 or 5xx: <METHOD> <URL>: status <n>: <body>
//   - Transport error or oversized body: <METHOD> <URL>: <error>
//   - Body read error: read <METHOD> <URL> response: <error>
//   - Rate limit GitHub returned: <METHOD> <URL>: rate-limited by GitHub (status <n>), next request in <wait>: <body>
//
// With an empty body, status and rate-limit errors end with the status or wait and no colon. This
// applies to client notes, installation lookup and token errors, Ref, Dir, DirFiles, Deliveries,
// Redeliver, StatusError and RateLimitError.
//
// StatusText omits all 2xx response bodies. A 2xx rate-limit error can show GitHub’s limit
// wording, but never the response body. A success body can contain the data requested, such as an
// installation token.
//
// CheckSource and Branch errors apply the same formatting, but those API calls do not record a
// health cause.
//
// For a GraphQL 200 that indicates a limit, the cause uses only top-level secondary-limit text and
// relevant errors joined by "; ". An error is relevant if its type is RATE_LIMITED
// or its message names the secondary limit. An error with both fields prints as <type>: <message>.
// Without that wording, the cause shows X-RateLimit-Remaining, X-RateLimit-Reset and Retry-After
// as <name>: <value> for each header GitHub sent. It omits other errors and all response data,
// including any private pull requests and checks.
//
// RateLimitError itself omits the response body for every 2xx status. This also keeps the data out
// if a loop records that error before a client note.
//
// The loop can report a failure when it abandons part of the configured read, including a database
// error that makes it abandon that work. It uses the loop’s own error and includes the repository
// if known.
//
// Redelivery reports a failed delivery listing, a refused redelivery request or a rate limit that
// stops the sweep.
//
// The delivery reconcile's CI-results repair reports a token lookup failure, a run listing or read
// it cannot complete, including an oversized response. The App coverage check logs missing project
// defaults in repositories_without_app and notes a failure on the delivery reconcile's attempt.
// That check does not include repositories named only by an issue.
// After a completed coverage check, it waits at least delivery.AppCheckInterval before checking again.
//
// A failed REST status read counts, including HTTP 403, 404, 422 and 5xx, a transport or decode error,
// or a listing beyond its page bound. A rate limit that stops the pass counts separately, even at
// its start. A read cut short by the pass deadline does not count.
//
// Architecture import reports a failure during token resolution, Ref, Dir or DirFiles. Examples
// are a missing installation, missing Contents permission or a missing branch. A note rejected for
// size does not count.
//
// Delivery reports a deploy repository permission failure or a failed read of merged, partial or
// head pull requests, the close step, workflow runs or stored attribution inputs. It reports a head
// it cannot reread or attribute with its commit messages. It also reports an unreadable partial
// pull request or unreadable stored attribution inputs when those responses cannot be treated as
// missing data.
// This includes a 403 that prevents completion of a partial pull request.
//
// Both the client and loop can note the same failure. The first note supplies the cause.
//
// The following outcomes do not fail a pass. If the pass sent a request and met only those
// outcomes, it records succeeded.
//
// Responses treated as data do not count. Redelivery marks a request that returns 404 as Expired.
// Delivery marks a partial pull request as unfetchable on 404, 410 or ErrNoInstallation.
// It marks a workflow run's jobs as unfetchable on 404 or ErrNoInstallation.
// If a pull request is gone or its repository has no installation, delivery keeps its stored
// attribution inputs. If there are none, delivery marks the row as unfetchable.
// Delivery stamps a head as read if it is missing or the App cannot access it.
// Architecture treats a directory that returns 404 as an empty model.
// HTTP 304 also does not count.
//
// Delivery retries a page after 502, 504 or a timeout, up to githubPageAttempts. When a retry
// succeeds, the recorder discards earlier notes. If retries fail, it keeps the final one.
//
// A superseded architecture import try is discarded when a later try reaches GitHub. A stored rate
// limit that blocks a request also counts as reaching GitHub. If retries end before reaching
// GitHub again, the last try that reached it supplies the notes.
//
// Other errors do not count. Examples are NATS or database failures outside the read, attributing
// stored pull requests, recording issue.deployed, an oversized note, invalid note text or a
// refused projection. Architecture file errors go to architecture_sources.last_error.
//
// A delivery workflow backfill does not fail its reconciliation pass. The GitHub client still
// records its own request failures.
//
// # Statements with bounds of their own
//
// Each statement that Query Insights named past 30 s, or in its band of 16.8 to 67 s, and that the
// server still sends keeps a bound of its own, other than a statement whose only work is to take a
// lock (Lock waits, below). A statement before it sets the bound and one after it gives the
// earlier bound back (store.QueueStatementTimeout, store.WriteBatch.QueueStatementTimeout), or the
// bound holds for its transaction or pipeline alone (store.StatementTimeoutSetting,
// store.QueueBoundedRead). The bound is twice the statement's longest measurement, rounded up to
// 10 s, or 140 s where only the band is known. Each path below is under internal/dispatch:
//
//   - 340 s, objectReadStatementTimeout: the object pass's reads (graphcensus/projects_backfill.go,
//     objectRead).
//   - 170 s, backlinkCountStatementTimeout: the backlink counts (refs/backlink_counts.go,
//     BacklinkCounts and QueueBacklinkCounts), and the ask's count, whose read holds the live count
//     wherever no stored count is exact (refs/kept_counts.go, QueueAskBacklinkCounts). The
//     kept-count worker's reads keep its own transaction's bounds (refs/kept_counts_worker.go,
//     keptCountBegin).
//   - 150 s, windowsStatementTimeout: the block windows' write (refs/blocks.go, writeWindows).
//   - 150 s, versionInsertStatementTimeout: a document version's insert (docs/mutation.go,
//     versionInsert).
//   - 140 s, appendStatementTimeout: each statement of the graph tuple append
//     (graphstore/append.go, queueAppend).
//   - 140 s, suggestionPageStatementTimeout: the suggestion outcomes sweep's page
//     (api/suggestion_outcomes.go).
//   - 140 s, searchTermRefreshStatementTimeout: the search terms refresh (api/related_terms.go).
//   - 140 s, issueReadAtCutStatementTimeout: an issue's read at a cut, ?as_of=
//     (api/issue_queries.go, readIssueParts).
//   - 140 s, versionEventStatementTimeout: the version's event read (docs/block_index.go,
//     versionEventID).
//   - 140 s, ownersStatementTimeout: the whole-text owners read (docs/block_index.go, ownersRead).
//   - 140 s, scanStatementTimeout: the embedding queue's scan (embedqueue/queue.go, scanPending).
//   - 120 s, edgesStatementTimeout: the references' edge read (refs/graph.go, readEdgeRows).
//   - 110 s, commitStatementTimeout: the embedding queue's commit (embedqueue/queue.go,
//     commitEmbeddings).
//   - 70 s, priorityReadStatementTimeout: the full priorities read (api/priority_queries.go),
//     priorityReadQuery.
//
// Statements that no Query Insights row names keep a bound of their own as well:
//
//   - 10 min, textTreeDropStatementTimeout: the guarded drop of a detached partition of text_trees
//     (store/text_tree_partitions.go, guardedDropTextTreePartition), whose time is the unlink of
//     its files.
//   - 5 min, walkedColumnsAnalysisTimeout: the census backfill's analyze of the columns its walks
//     read their rows by (graphcensus/backfill.go, analyzeWalkedColumns), the migration runner's
//     bound for a transactional migration's statements (pgmigrate.MigrationStatementTimeout).
//     Nothing has measured it at production's size, and a backfill that fails costs more than a
//     slow analysis.
//   - 55 s, textTreeDetachStatementTimeout: a detach of a partition of text_trees and its
//     FINALIZE (store/text_tree_partitions.go, withDetachTimeouts), and the repair's attach of a
//     detach-pending partition again (attachPendingTextTreePartitionAgain). The boot repairs on the
//     shared pool, whose sessions opened after the role-default migration start at the role's
//     default, and the fill pass on the display tree pool, at TextTreeStatementTimeout.
//
// The index of a whole version of a document runs under a bound of its own, since its reads and
// writes grow with the version's blocks: a 150,000-block version's settlement measured its
// graph_nodes insert at 17.8 s and its document_blocks insert at 23.1 s alone on a build runner,
// and past 30 s under load.
//
//   - 150 s, wholeVersionStatementTimeout, for every statement of the transaction, its reads and
//     its write phase (docs/reference_excerpts.go, wholeVersionBeginQuery), where no wait of the
//     transaction must stay unbounded: a document settlement's (docs/settlement.go,
//     settleRoomWithin) and the block-index reconciliation's pass over an owed document
//     (docs/block_index.go, indexOwedDocument), which indexes each document whose write left its
//     blocks to it. A statement in it that keeps a bound of its own (the version insert at 150 s,
//     the tuple append and the version event's read at 140 s) gives this one back after it, and
//     its lock waits keep this one (Lock waits, below).
//   - 150 s, wholeVersionStatementTimeout, for the index's reads and every write it queues alone
//     (docs/reference_excerpts.go, boundWholeVersionIndex), in every other transaction that
//     indexes a version: a request's version write (an edit's, a named version's, a rebuild's, the
//     anchor of an ask's or a comment's, a comment's delete), an upload's and an issue creation's
//     (indexRenderedVersion; for a version of more than deferBlockIndexBlocks blocks
//     indexDeferredVersion's typed-node pass and references; for a version with no rendering
//     indexUnrenderedVersion's references), and the decisions step's restore. The index gives the
//     transaction back the bound it had, kept in settings of its own, so the transaction's other
//     statements and its lock waits keep theirs. The one lock wait of an index's references, the
//     excerpt clear a version owes while a process of an older build serves (refs.ClearExcerpts),
//     runs after the index gives its bound back.
//   - 150 s, blockRefsStampStatementTimeout, for a document's block_refs stamp after its event
//     (refs/refs.go, queueStamp), which names every block_refs row the index wrote, so it grows
//     with the version's mentions, on every path that stamps a document, set before it and given
//     back after it.
//   - 150 s, excerptWriteStatementTimeout, for the two statements outside a version's index that
//     write every mention row of one document (refs/excerpts.go): the reconciliation's record
//     (RecordExcerpts) and the marking's owe of each stale document (MarkStaleExcerpts), set before
//     them and given back after them. At 150,000 mention rows of one document they took up to
//     20.6 s and 12.0 s, past a third of the default.
//
// Not every statement that production measured past 20 s keeps a bound of its own. Twelve rows of
// production's pg_stat_statements measured at 30 to 64 s, and its row of 4,809,105 calls with a
// longest of 141 s and a mean of 8 ms, are statements that no Query Insights row names. They run
// under the role's 30 s default.
//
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
// Review, not a code rule, holds the server's source to this section: a statement that takes a
// lock that waits reaches Postgres through one of the helpers above, or this section names it
// with its reason. api/going_grant.go's goingTokenCaller takes its token row's lock clause as a
// parameter (lock, which goingGrantCallerOn sets to for share when a storing call holds the grant,
// and passes from its token case); it reads its answer (the token's owner, name, scopes,
// revocation and expiry, in a materialized with) under the role's default, as the row locks above
// that do other work do.
//
// # Caller share of database time
//
// Each access-log line's db_ms is charged to its caller (accesslog.Shares) as the line is written.
// The time is counted by caller kind in envoy_dispatch_caller_database_seconds_total (Prometheus
// metrics, above). Once a minute, each caller that held more than a tenth of it is logged. The
// caller is the first of these that applies:
//
//   - person: a signed-in person, by the login the line names.
//   - session: a session, by the id the line names, whether the request named it or a
//     broker-issued token proved it.
//   - token: a personal token or a service-account token, by the token's own id (agent_tokens.id or
//     agent_read_tokens.id, or the verified jti, else the bound pod's uid), never its owner or
//     subject.
//   - address: the line's address. This takes the shared token with no session, a request with no
//     credential, a broker-issued token that proved no session, and a personal or service-account
//     token whose own id is empty.
//
// The key is cut to 256 bytes, as the line cuts its text. A charge sends no statement and refuses
// no request.
//
// A broker-issued token that proves a session is logged as that session on every route the token
// reaches, a read included: caller_kind=session, caller=<session> and
// credential=broker-token:<writer>. A line with caller_kind=broker-token is for a broker-issued
// token that proved no session. Its caller is the person the token acts for, or service:<service>
// for a token that names no person.
//
// accesslog.Caller supplies each search record's caller_kind and caller_id. They match the
// access-log line's caller except where accesslog.NoteBrokerToken noted a broker token that proves
// a session and no later note replaced it. The line then names the session with
// credential=broker-token:<writer>, while the record keeps broker-token and the writer.
//
// At each UTC minute boundary the server logs, at INFO, one line for each caller whose time in the
// minute that ended is more than a tenth of the time charged in that minute, largest first:
//
//	time=2026-10-25T05:56:00.003Z level=INFO msg="dispatch: caller share" minute=2026-10-25T05:55:00Z caller_kind=person caller=alice@example.com db_ms=4210 share=0.412 process_db_ms=10218
//
// minute is the minute's start. caller_kind and caller are the caller as charged. db_ms is the
// caller's time in that minute. share is that time over process_db_ms, the process's time, to three
// places. A caller at exactly a tenth is not logged, and a minute with no charge logs nothing.
//
// The ledger holds the current minute and the one before. When a boundary passed while the process
// could not run, each held minute that has ended is logged once, oldest first. A stopping process
// logs no more lines; the counter holds the time of the minute it did not report. Each process
// keeps its own ledger, so a caller's share is a share of the process that served it.
//
// [Operating limits]: https://cybermonklabs.github.io/legion/dispatch/reference/limits/
package main
