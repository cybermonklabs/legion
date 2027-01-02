---
title: Idle transactions
---
## Idle transactions

Postgres ends a session of Dispatch that sits idle inside a transaction for 15 seconds (`idle_in_transaction_session_timeout`, which every connection of `store.Open`, `store.Connect` and `store.ConnConfig` sends).
The transaction rolls back and its locks go free, so a process that freezes or loses its link to Postgres does not hold up other writes without end.
The next statement on the session fails with SQLSTATE `25P03`, a `5xx` for the request, which can be sent again under its `Idempotency-Key`.
A session that waits for a lock runs a statement and is not idle.

A pooler between Dispatch and Postgres must pass the startup parameter `idle_in_transaction_session_timeout`.
PgBouncer refuses a connection that sends a startup parameter it does not know.

### Transactions that wait for other work

A transaction that waits for work outside Postgres ends that work by a limit of its own, and may then sit idle for that limit plus the 15 seconds (`store.AllowIdle`, `store.AllowIdleDuring`):

- 60 seconds for the load of a document, for a command run's calls and for the writes under a pull request head's lock.

- 70 seconds for the document's previous writer.

- 5 minutes for a standalone compaction read.

Closing a deleted document's room has a five-second transaction deadline, including the wait for the owner lock.
The transaction sets an idle allowance after it checks the document under that lock.
Dispatch gives the persistence worker five seconds to compact a room on unload.

- What is left of a search's 15 seconds, for the embedding of its query and for the other connections that serve a search by meaning.

The commands `census --store`, `stored-order`, `issue-records` and `delivery-audit` have no limit on their work.
Each computes over what it reads in read-only transactions, or writes it out, and its session may sit idle for 5 minutes and 15 seconds between two statements of one.
Neither they nor a compaction's read hold a lock that a write waits for.

The edits of a document have no limit on their computing.
Between two steps, a request that began to compute them more than a second ago lets its session sit idle for 75 seconds, up to its commit.
A first step that computes for longer than 15 seconds still loses its session.
A server that freezes over such a request holds the locks of the document and of its issue for up to those 75 seconds, unless another process replaces it as the publisher of the events outbox ([below](#what-a-frozen-process-can-still-hold-up)).

Some transactions have a limit of their own in place of the 15 seconds.
The streamed v1 issue list and the streamed v1 list of a project's current artifacts use `DISPATCH_ISSUE_STREAM_BOUND` as their idle timeout (130 seconds by default).
A batch of the search items worker uses 30 seconds, a write under a lease's fence and the two passes over the text of versions use 10 seconds each, and the task progress worker uses half a second.

### What a frozen process can still hold up

A frozen process or a cut link still holds up a write for about 15 seconds for each of its sessions that stands ahead in the lock's queue, and for up to 85 seconds for a session that froze while it waited for other work or computed edits.
A batch of the search items worker that froze holds the lock of the search items for about 30 seconds, which the fills of the search counts and a search's own drain wait for.
A step of the search index compaction keeps the lease `search-index-compaction` for about 15 seconds after its process froze, or after its statement ended where one still ran, up to about 20 minutes and 15 seconds in all, and longer by the clean-up of a step that its `statement_timeout` ended.
No other step runs until then.
The write-out of a keyword index keeps its lease, `search-index-write-out` or that of the steps, in the same way for up to about 4 minutes and 15 seconds, and until it is free searches of the one keyword list score more rows one by one.
A lock that a session holds outside a transaction, such as a document room's, has no limit.

Another `worker` process can release some of these locks sooner when it takes the events outbox from a frozen publisher.
The frozen publisher's hold lapses within 6 seconds, and the new process first ends the sessions that wait for their client inside a transaction begun before the lapse ([Roles](/legion/dispatch/running-dispatch/#roles)).
It looks again for at most 2 seconds, because a freed lock can pass to another transaction of the frozen process.
Work in progress, such as an index build or a VACUUM, goes on.
The times above still apply to a frozen process that does not publish the outbox, to a replaced publisher whose sessions the new one could not end, and to a statement that was still at work at the last look and then left its transaction idle.
The take-over cannot find a session that shows no process ID: a step of the search index compaction, the write-out of a keyword index, a session that builds indexes, or a reading transaction of the meaning vector prewarm pass.
If one of these freezes inside a transaction, the idle limit of 15 seconds ends it.
None of them locks a row that the new publisher needs, so its first events go out all the same.
If the publisher froze just before the commit of a write that had locked the hold's own row, the new publisher waits up to 15 seconds for the hold itself.

### The counter and the log

`dispatch_db_idle_transaction_sessions_ended_total` on `/metrics` counts the sessions of the store's pools that Postgres ended for sitting idle in a transaction, whichever limit ended them.
On a healthy server three things can add to it: the task progress worker, whose limit is half a second, an edit with one step that computes for longer than its limit, and a client whose request is refused and which then stops sending the rest of it, or stops reading a long refusal.

A process that goes on logs `dispatch: Postgres ended a session that sat idle in a transaction past its limit` with the pool, the backend's process id and the place in the code.
The log takes the pool's name from `store.PoolTable`, or `request` for the request pool, and the `pool` label of `/metrics` (`store.Pool.Stats`) is another one for these pools:

| Log | `/metrics` |
| --- | --- |
| `request` | `request-role` |
| `shared` | `requests` |
| `lease` | `leases` |
| `listener` | `listen` |
| `delivery relay` | `relay` |
| `room appends` | `room-appends` |
| `document checks` | `document-checks` |
| `event horizon` | `horizon` |
| `event wakes` | `event-wakes` |
| `display tree fill` | `text-trees` |
| `background index builds` | `index-builds` |
| `GitHub bulk GraphQL` | `github-graphql-bulk` |
| `GitHub targeted GraphQL` | `github-graphql-targeted` |

Postgres's own log names the same id beside `terminating connection due to idle-in-transaction timeout`.
A process that stays frozen logs and counts nothing, so its sessions show in Postgres's log alone.
Work that its own limit ends logs `dispatch: work that a transaction waits for reached its own limit` with the work, the limit and the place.
