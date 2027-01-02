---
title: Reads at a past time
---
## Reads at a past time

A fraction of a second in `as_of` follows a period, though Go's `time.Parse` also reads a comma.
The time in UTC must be in year 1 or later, because the literal that Dispatch writes names no era.
PostgreSQL's timestamp precision is one microsecond.

Resolve the caller before the cut goes on the context, because a resolution can write the caller's own bookkeeping.

An answer at a cut leaves a member that the records cannot supply out of its object rather than write it as `null`, because `null` already means "none" on these answers; three exceptions remain: a delivery attempt that no event dates gives `error` as `null` and `duplicate` as `false`, `resolved_repo` is `null` where no record gives the project's default repository, and `progress.tasks` is `null` where the spec's version at the cut cannot be read.
A session's answers give an empty `text` for a body that no record gives.

## Fields left out at a cut

The route roster and the Envoy listener keep no past state.
The reference graph combines present projections with tuple history, so it cannot supply past backlink counts or past block links at a cut.
Imports replace the component rows, so those rows cannot supply a past component model.
Events do not record design-gate lists, snooze deadlines, block tokens or embeddings, so replay cannot recover those values.
`pull_request_heads` keeps only the present state, so it cannot supply an issue's pull request at a cut.
`issue_role_session_holders` keeps only the present sessions, so it cannot supply the holders of an issue's roles at a cut.
A result's `not_counted` can depend on the live deploy, or on the issue's present workflow steps, selected plan or role holders, so a read at a cut leaves it out there.
An ask's events do not give a complete history of its revision or part ids, so unchanged text cannot prove those values at a cut.
The block index can be rewritten after a version is saved with no record of when, so it cannot date a check's version, digest or moved words.
A reply's event carries the block that it quotes as it was then, but no event carries the blocks of a comment or message, so that block's text or removal state at a later cut cannot be reconstructed; the block of a deleted post reads removed with no text at every cut, even one before the delete.
Stored markdown preserves typed-block ids, but not untyped-block identities or table row and cell ids; the historical block index can identify an untyped block only where it retains the version and the text is unique.
An old document version stored without a token has no dated record from which to recover one.
A review whose `content_sha256_source` is `backfill` took its content hash after its insert, with no event and no record of the time, so its hash and source are unknown at a cut.
The person an ask waits on can be unknown where no event at the cut records the project default.
The migration that filled approval-request documents appended no event, so an ask whose latest event at the cut predates 2026-11-04T16:42Z can lack them.
An event can hold only a truncated comment body, and edits before `post_body_history` can replace the rest without retaining it.
The time at which the outbox settles an event does not show when each topic received it.
Where no receipt or reply event at the cut dates a delivery attempt, its state and the fields written by the send cannot be reconstructed.
The `send_*` columns of an attempt are dated by its own row: the key, the event and the number of tries from `send_queued_at` on, the first try from `send_first_tried_at` on, and the end, the last error and the receipt from `send_ended_at` on.
No record dates each try, its holder, the time of the next one or the end of a kept copy, so a read at a cut gives the number of tries as it is now, and `send_holder`, `send_holder_epoch`, `send_next_try_at` and `send_ended_envelopes` as `null`.

## Tables read as they stand now

A statement at a cut reads a table that has no shadow as it stands now, so such a read must not show content from after the cut.
The access predicates read present grants, so an earlier cut cannot restore the right to read content.

Three tables hold only the state of Dispatch's own machinery, and no content:

- `issue_task_progress_rules` holds, for each issue, the version and the rule that its present stored task count was read by.
  The stamp says whether the stored count is right for the version that it names (`docs.TaskProgressDrift`), and the shadows of `artifacts` and `artifact_versions` decide which version the cut holds.
  So a stamp of a later version never makes a cut trust that version's count.

- `search_text_versions_fill` holds how far the fill of the keyword table reached, which decides whether a search at a cut is answered (`store.TextVersionsAt`), the token that says which marks count, and whether each stored version has its end (`ends_written`).

- `session_projects_filled` records that the fill of `session_projects` finished, which decides whether `access.SessionClause` reads a session's project pairs.

These tables decide who may read, as it stands now:

- `access_group_members`, `people` and `project_access` give the present membership and grants.

- `item_person_mentions` decides which logins a limited member can see in the answer.

- `graph_nodes` gives only a node's visibility (`refs.VisibleKind`, `refs.VisibleEnd`), because the store keeps no history of it.
  For a direct message it also gives the parties and the writer, so that `access.DirectPostClause` decides whether the caller may read it today.

These tables hold content, and a read at a cut uses only the rows that the cut allows:

- `artifact_version_forms`: the form rows of the versions that the `artifact_versions` shadow gives.
  A version's form row is written with the version, and a later change to a delta changes no text.

- `ask_block_texts` and `comment_block_texts`: the texts that a meaning hit covers, of an ask or a comment whose text did not change after the cut.

- `ask_blocks`: the node and the id of the part that a reply names, which the reply's own row names.
  A read that gives the reply leaves out the part's text and whether the part is removed (`core.ReplyBlockAtTheCut`).
  A read that gives the ask leaves out the ask's revision, the ids of its options and the id of its answer (`asks.LeaveOutParts`).

- `comment_blocks` and `message_blocks`: the node and the id of the block that a reply names, and the blocks of a deleted post, which read removed with no text.
  The block index rewrites these rows with no event, so the answer leaves out the text of every other block that a reply names, and whether it is removed.

- `comment_mentions`: the mentions of a comment that the cut holds, where `added_at` is null or at or before the cut.

- `delivery_intents`: the first try and the end of an attempt that the cut gives as failed, where `settled_at` is at or before the cut.
  A session's answers also take the intents that their post's own write created at or before the cut, whose attempt had no receipt by the cut (`pendingIntents` in `sessionanswers`).
  The receipts of attempts that a Retry in another mode replaced do not count there.
  Such an intent names the event that its write appended beside it, and shares that event's `created_at`.
  Where the attempt's shadow has no delivery mode, a listed post's mode comes from the newest intent of that post and target created by the cut, whoever wrote it.

- `event_recipients`: the rows of an event that the cut holds, each where the write wrote it at the event's commit (`at_commit`), or else where the event's `published_at` is at or before the cut (`recipientsArm` in `sessionanswers`).
  The outbox's lookup path or the catch-up pass can write such a row after the cut, and nothing deletes a row that a read can list.

- `message_send_request_keys`: the key of a message that the cut holds, which the transaction of a direct Send writes and nothing changes.

- `document_blocks` and `document_search`: only the documents whose newest version at the cut is their present newest version.

- `document_block_texts`: the newest text of each block at or before the document's version at the cut, where `document_indexed_versions` holds that version.

- `embeddings`: the windows of items that did not change after the cut, embedded at or before the cut.

- `workflow_task_attempts`, `workflow_run_launches` and `workflow_run_reports`, in the runs of an issue: the attempts that started at or before the cut, less those that an import brought later (`workflow_task_imports`), the end of a launch at or before the cut, and the reports that Dispatch accepted by then.
  No record dates the rest of a launch, so the answer leaves each member out that only those values give (`workflowstore.IssueNativeRuns`).
  A step that an import carried on as an attempt is its step record until the cut holds the accepted report, and from then it has the attempt's end: no record dates that import.
  Before the report, the answer leaves out `ended_at`, `model` and `result` where the attempt's launch had ended by the cut or is retired now, or where the attempt has more than one launch.

- `post_body_history`: the body that the first edit or delete after the cut replaced, for an event since the table began.
  The history read of one post takes as many of its first rows as the post has such events at the cut (`asof.CommentHistoryRowsAtCut`, `asof.MessageHistoryRowsAtCut`).

- `search_text_versions` and `search_text_versions_spec`: the version of each item that held at the cut (`store.TextVersions.SQL`).
  A meaning arm at a cut takes the version of the highest `event_seq` of those that started at or before the cut, which is the same version.

- `text_trees`: the tree of a text that the read shapes, by that text's sum and the block schema that the server serves now.
  A tree is made from its text and that schema, so a read at a past time shows the words of that time in today's schema.

## Read-only tokens with a cut

Dispatch does not compare a read-only token's cut with `now()`, because the broker refuses a cut later than the trade.

## Request refusals

On a route that answers `as_of`, unless the caller's read-only token carries a cut, `asOfGate` rejects a query that names `as_of` and does not decode (`400 INVALID_AS_OF`), because `url.ParseQuery` can drop the pair that names the requested cut.
A client must require `Dispatch-As-Of` when it asks for a cut, because a build without past-time support can ignore the query parameter and answer the present.

## Search at a cut

The meaning statement must leave time for the keyword fallback: giving meaning the whole search bound produced `503 SEARCH_TIMEOUT` on production, while the keyword statement alone took 2.9 s.
The present-time fallback's one-second allowance cannot cover that measured keyword read.
The reads that complete a page at a cut have at least `searchAfterPageBound` of their own, so that a fallback page found at the end of the bound is still answered.
The keyword fill sets `idle_in_transaction_session_timeout` so PostgreSQL frees the cursor-row lock if a batch stalls inside its transaction.

Dispatch disables PostgreSQL JIT compilation: compiling a meaning search at a cut took 7.5 s of an 8.3 s read.
Production's Cloud SQL runs with JIT off too, so a time measured with JIT on includes compilation that production never pays.
A statement bound to a cut holds the cut in its text, so Dispatch sends it in pgx's describe-cache mode: the default mode would leave a prepared statement on the connection for each cut.
pgx has no mode for one batch, so Dispatch sends a batch's statements at a cut one at a time, but for a one-trip batch (`SendBatchInOneTrip`), which it encodes itself and sends whole.
Name each base table of a shadow with the schema `public`, so that no shadow reads another shadow.
A moved post at a cut is its comment: the comments shadow reads that post's `message.*` events through `events_message_state` beside its own `comment.*` events (`commentStates`, `asof/shadows_posts.go`), and no shadow reads a message table.
The keyword table's versions of kind `message`, which a build before this one wrote of a post that was a message, read as the versions of the comment with that id (`store.TextVersionKinds`).
Write each shadow `NOT MATERIALIZED`, so that PostgreSQL pushes the statement's own filters into it and drops the columns that the statement does not read.
A materialized shadow is read once, but for every row of its table and with every column.
On a copy of production's event log, the issue listing took 6.7 s against 8.5 s with the `issues` shadow materialized, one issue's row 0.15 s against 7.5 s, and an issue's asks 0.4 s against 11 s.
The approval-event GIN index carries `payload ? 'approval'` in its predicate so unrelated ask-event queries do not imply the partial index and scan it whole; candidate reads must state the same predicate to use it.
Its `fastupdate` setting stays off so lookups do not scan a pending list of unrelated event writes.
Build it concurrently outside a transaction so ordinary event reads and writes can continue; a failed build can leave an invalid index, which the migration runner removes before retrying.

Outside the event log's own reads, a member whose payload key an older event lacks, because its column held nothing then, is not left out, but for `approval.documents` and `anchor.block_id`: the answer gives its default.
An invalid omission must discard the handler's answer, because it can otherwise expose a present value as a past one.
If the status has already gone out, abort the response rather than letting a partial body look complete.

**The error of a cut.**
Dispatch dates events and most append-only rows by transaction start time rather than commit time, so a write that begins before the cut and commits after it reads as made at its start.
A priority tuple takes its handler's clock, so its error is at most the length of its transaction plus any difference between the server's clock and the database's.
A close stamps `closed_at` with `clock_timestamp()`, so it can be later than the cut when the cut falls inside the close transaction.
A close recorded by a build from before `as_of` carries its transaction's start, so `closed_at` at a cut can be earlier than the time the row held.
Read the timestamp from the newest state event at the cut, not the present issue row, which can reflect a later close.
The longest write request in a sample of production's access log took 46,578 ms, which bounds that request's transaction time.
The sample contains 20,000 write requests lasting at least one second, from 2026-11-16 00:55Z to 2026-11-19 21:22Z; it does not bound every production write.
In the event log on 2026-11-19, an event was up to 249 s older than an event with a lower id, and up to 8.9 s older than an event with a lower sequence within one issue.

**What a read at a cut builds.**
A shadow gives every row its table held at the cut, so a statement that keeps few of them can first pick those by a test of the present rows, and then read only the picked rows at the cut.
The pick can hold a row too many, which the statement's own test of the row at the cut leaves out, and never one too few.
`GET /api/v1/asks/open` picks, of the asks of its project or its session that the caller may see, those that are open now or that closed after the cut by their row's own time (`asof.OpenAskCandidates`).
With `since` it also asks if any ask of that project or session, closed or not, opened from then to the cut, and builds such asks one by one until one existed at the cut (`asof.AskCandidatesSince`).
A row's time can be a server's clock, and an event's is the database's, so the pick keeps an ask whose row closed up to an hour before the cut.
The pick of the documents allows the same hour for another reason.
A document's first version carries the start of its transaction and its row the time of the insert, so the row is later by the time that the transaction had run.
A document whose transaction had run for more than an hour is found only from an hour before its row's time on, not from its first version's time.
The two reads of a session's answers, `GET /api/v1/agents/{session_id}/answers` and `GET /api/v2/agents/{session_id}/answers`, pick the comments with an attempt to that session (`asof.PostsAttemptedTo`).
The text of a document builds only the asks whose row names its issue, since an ask block can move to another document of the issue, or, where the text is on no issue, the asks whose row names the document.
A block with no ask of its own can be a copy, and the read that looks for its source builds the asks of the same issue, or of the project's documents that are on no issue.
The state of a delivery attempt is `sent` once a reply answered it at the cut, and else comes from its newest receipt at the cut, which the comment's id finds through `events_comment_receipts`; an attempt of a moved post that a build before release 1 made has its receipt in a `message.delivery` event, which `events_message_copy` finds.
So the events of other kinds on an issue, and the attempts on other posts, add no work to a read of an issue's comments or of a session's answers.
A pick that is joined takes a `lateral` lookup with `offset 0`, which PostgreSQL runs once for each row by its key: a plain join or an `in` lets it read the whole table of documents or issues, and write what does not fit in memory to disk.
The issue lists, `GET /api/v1/issues`, `GET /api/v2/issues` and `GET /api/v2/projects/{key}/issues`, filter and order an issue that nobody touched since the cut by its row as it stands, and build only the others from their events (`asof.IssueRowsAtCut`).
Each then builds the issues it lists by their keys, so the issues it does not list and that nobody touched add no read of events, with three exceptions.
A filter of the closing time (`closed_since` and `closed_before`, or `closed_from` and `closed_to`), or `sort=closed_at` in either direction, reads one event of each closed issue.
`ref` reads the newest state event of every issue, since the links of an issue at a cut stand in no other record.
`advances` of `GET /api/v1/issues`, without `own=true`, reads them too, once for each level of the issue trees, for the parents of then.
`advances` of an `/api/v2` list, without `own=true`, walks from the issues that name the priority down to their children (`issuekit.IssueCandidateChildren`).
For each issue it reads the state events that ever named it as a parent, and looks each issue of those events up by its key as it stood at the cut.
So its work grows with the issues of the priority and with their state events, and not with all issues.
At the present the `/api/v2` lists read tables that are kept up to date with each write and hold no past state, such as `issue_resolved`, `priority_members` and `issue_last_event`, so at a cut they send a statement of their own that names none of them (`issues.answerIssueListV2AtCut`).
A page of an `/api/v2` list at a cut is found again from its `offset`, and the same `as_of` gives each page the same list, so an issue made, moved or closed after the cut, between two pages, is neither skipped nor shown twice.
A write that begins before the cut and commits between two pages is the exception, as under "The error of a cut": the later page can then skip an issue or show one twice.
An issue's row can speak for the cut because each write of a column that `asof.IssueRowsAtCut` names raises `updated_at` to at least its event's time: a write that changes one without raising it would show in the past.
A post kept for a role with no holder has a receipt that names no agent.
From the reply that answers it on, a read at a cut names the agent that its row names.

**What a read at a cut costs.**
On a generated database of 1,343,176 events and 30,241 issues, a page of 50 of the 10,295 issues of one project took a median of 42 ms at a cut a day back, which 1,306 of them changed after, and 97 ms at a cut that nearly all changed after.
The whole project, 9.7 MB of answer, took 1.8 s and 1.5 s.
The time grows with the issues that changed since the cut and with the issues listed.
The issue with the most events took 1.3–2.9 s to read at a cut on its first run and a median of 0.6–0.8 s where it ran three times, against 0.8 s and 0.2 s at the present.
On a copy of 1,127,985 events, with PostgreSQL restarted before each query and the copy in the pod's page cache, the commonest-word keyword search took 6.3 s on its first run and 5.7 s warm.
A common word took 2.9 s and 2.6 s, and no past-time first run in that cached-copy measurement exceeded 6.3 s.
Outside the page cache, first runs took up to 15.1 s; the present commonest-word search took 16.6 s there, against 4.8 s in the page cache.
A query of excluded words alone, matching nearly every post at the newest event, took 19 s warm.
Those keyword measurements exclude document text, which the event-log copy does not hold.

