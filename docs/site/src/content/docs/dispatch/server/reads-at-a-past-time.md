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
A result's `not_counted` can depend on the live deploy, or on the issue's present workflow steps, selected plan or role holders, so a read at a cut leaves it out there.
An ask's events do not give a complete history of its revision or part ids, so unchanged text cannot prove those values at a cut.
The block index can be rewritten after a version is saved with no record of when, so it cannot date a check's version, digest or moved words.
A reply's event carries the block that it quotes as it was then, but no event carries the blocks of a comment or message, so that block's text or removal state at a later cut cannot be reconstructed; the block of a deleted post reads removed with no text at every cut, even one before the delete.
Stored markdown preserves typed-block ids, but not untyped-block identities or table row and cell ids; the historical block index can identify an untyped block only where it retains the version and the text is unique.
An old document version stored without a token has no dated record from which to recover one.
The review-hash fill appends no event and records no fill time, so a backfilled review's hash and source are unknown at a cut.
The person an ask waits on can be unknown where no event at the cut records the project default.
The migration that filled approval-request documents appended no event, so an ask whose latest event at the cut predates 2026-11-04T16:42Z can lack them.
An event can hold only a truncated comment body, and edits before `post_body_history` can replace the rest without retaining it.
The time at which the outbox settles an event does not show when each topic received it.
Where no receipt or reply event at the cut dates a delivery attempt, its state and the fields written by the send cannot be reconstructed.

## Read-only tokens with a cut

Dispatch does not compare a read-only token's cut with `now()`, because the broker refuses a cut later than the trade.

## Request refusals

On a route that answers `as_of`, unless the caller's read-only token carries a cut, `asOfGate` rejects a query that names `as_of` and does not decode (`400 INVALID_AS_OF`), because `url.ParseQuery` can drop the pair that names the requested cut.
A client must require `Dispatch-As-Of` when it asks for a cut, because a build without past-time support can ignore the query parameter and answer the present.

## Search at a cut

The meaning statement must leave time for the keyword fallback: giving meaning the whole search bound produced `503 SEARCH_TIMEOUT` on production, while the keyword statement alone took 2.9 s.
The present-time fallback's one-second allowance cannot cover that measured keyword read.
The keyword fill sets `idle_in_transaction_session_timeout` so PostgreSQL frees the cursor-row lock if a batch stalls inside its transaction.

Dispatch disables PostgreSQL JIT compilation: compiling a meaning search at a cut took 7.5 s of an 8.3 s read.
Production's Cloud SQL runs with JIT off too, so a time measured with JIT on includes compilation that production never pays.
A statement bound to a cut holds the cut in its text, so Dispatch sends it in pgx's describe-cache mode: the default mode would leave a prepared statement on the connection for each cut.
pgx has no mode for one batch, so Dispatch sends a batch's statements at a cut one at a time.
Name each base table of a shadow with the schema `public`, so that no shadow reads another shadow.
The approval-event GIN index carries `payload ? 'approval'` in its predicate so unrelated ask-event queries do not imply the partial index and scan it whole; candidate reads must state the same predicate to use it.
Its `fastupdate` setting stays off so lookups do not scan a pending list of unrelated event writes.
Build it concurrently outside a transaction so ordinary event reads and writes can continue; a failed build can leave an invalid index, which the migration runner removes before retrying.

Outside the event log's own reads, a member whose payload key an older event lacks, because its column held nothing then, is not left out, but for `approval.documents` and `anchor.block_id`: the answer gives its default.
An invalid omission must discard the handler's answer, because it can otherwise expose a present value as a past one.
If the status has already gone out, abort the response rather than letting a partial body look complete.

At a cut, `GET /api/v1/agents/{session_id}/answers` reads the rows of `event_recipients` and the delivery intents under the rules that `asof.CutReadTables` states for them.
A row that a write recorded at its event's commit counts where the events shadow holds that event.
A row that the outbox's lookup path or the catch-up pass recorded, for an event that an older build wrote or published, counts only where the event's `published_at` is at or before the cut, whenever the row was written: the lookup path writes a session's row once its copy reached the session, while the event can still owe other copies, and the catch-up pass writes the rows of unpublished events too.
A delivery that a post's own write committed (its create, or an edit that adds a mention) counts where its intent was created by the cut and its attempt had no receipt at or before the cut, whatever it ended in.
A message's such delivery also counts where its only receipts by the cut are those of attempts that a Retry in another mode replaced, until a later attempt has one.
A `/` or `!` command that a person sent to the session itself, outside a broadcast copy's thread, whose newest attempt by the cut is a steer or an aside, has the `command_outcome` `not_known` while it counts so.
A delivery the listener took counts where its receipt is at or before the cut, and a delivery that any other Retry or an older build opened counts only so.
With `command_outcomes=true`, an accepted command whose attempt had failed by the cut with a recorded outcome or a recognized stopped receipt counts too.
So the answer gives its items and its total at every cut, and leaves out only the question of an item's ask whose wording at the cut no record gives.

**Cursor recovery during a rollout.**
At the present, a v1 answers read with no `max_chars` returns an opaque cursor whose format identifies the membership rules, where its wait of up to a second for the event log's horizon proved that horizon.
Otherwise it answers its present list with no cursor, and the consumer reads the whole list again for its next read.
A server refuses a well-formed cursor from the older rules with `409 ANSWERS_CURSOR_STALE`; malformed input remains `400 INVALID_QUERY`.
An older server refuses a cursor from these rules with `400 INVALID_QUERY`.
After either incompatible-cursor refusal, the consumer reads the whole list without `after` and replaces its cached items and cursor with that response, rather than merging it into the previous list.
Requests that alternate between builds can require repeated full reads until the rollout ends.
An older build's process that changes a delivery attempt or a delivery intent with no receipt or event is not seen by an after read until the session reads its whole list again.
For example, an older build's reply to a mention writes no receipt, so where a successor session wrote its `comment.answered`, the original session's after read misses the mention.
The v2 route returns full pages and takes no `after` cursor.
The agent host's `readSessionAnswers` also requests a full list with `maxChars`, so it uses no incremental-cursor recovery.

**The error of a cut.**
Dispatch dates events and most append-only rows by transaction start time rather than commit time, so a write that begins before the cut and commits after it reads as made at its start.
A priority tuple takes its handler's clock, so its error is at most the length of its transaction plus any difference between the server's clock and the database's.
A close stamps `closed_at` with `clock_timestamp()`, so it can be later than the cut when the cut falls inside the close transaction.
A close recorded by a build from before `as_of` carries its transaction's start, so `closed_at` at a cut can be earlier than the time the row held.
Read the timestamp from the newest state event at the cut, not the present issue row, which can reflect a later close.
The longest write request in a sample of production's access log took 46,578 ms, which bounds that request's transaction time.
The sample contains 20,000 write requests lasting at least one second, from 2026-11-16 00:55Z to 2026-11-19 21:22Z; it does not bound every production write.
In the event log on 2026-11-19, an event was up to 249 s older than an event with a lower id, and up to 8.9 s older than an event with a lower sequence within one issue.

**What a read at a cut costs.**
On a copy of 1,307,926 production events in a gVisor pod, the first issue listing took 2.9 s for 1,410 issues, 4.9 s for 5,465 issues and 12.7 s for 14,289 issues at the newest event.
The time grows with the issues at the cut, because the listing names `issues` in several places and PostgreSQL rebuilds the issues from their events at each one.
The present listing of 14,289 issues took 1.5 s on its first run and a median of 0.8 s over three runs.
The issue with the most events took 1.3–2.9 s to read at a cut on its first run and a median of 0.6–0.8 s where it ran three times, against 0.8 s and 0.2 s at the present.
On a copy of 1,127,985 events, with PostgreSQL restarted before each query and the copy in the pod's page cache, the commonest-word keyword search took 6.3 s on its first run and 5.7 s warm.
A common word took 2.9 s and 2.6 s, and no past-time first run in that cached-copy measurement exceeded 6.3 s.
Outside the page cache, first runs took up to 15.1 s; the present commonest-word search took 16.6 s there, against 4.8 s in the page cache.
A query of excluded words alone, matching nearly every post at the newest event, took 19 s warm.
Those keyword measurements exclude document text, which the event-log copy does not hold.
Synthetic random-vector timings are not a measure of production's meaning search, because random vectors give HNSW a different graph.

