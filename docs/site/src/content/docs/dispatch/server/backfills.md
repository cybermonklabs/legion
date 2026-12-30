---
title: Backfills
---
### Filling the keys of stored rows

A row of Dispatch belongs to a project or to an owner, which its key columns name.
A migration adds those columns empty, with a trigger that sets them on each later insert, and one background job of the server fills the rows stored before it (`store.FillKeys`).
The job starts after boot and holds the lease `key-fill`, so one process fills at a time.
On a database that already held rows when the job's control row was made, the job starts paused, and an operator starts it with one statement; on a new database it runs at once.
It keeps to a share of the time and a write-ahead log rate, which `duty` and `wal_bytes_per_second` of the same row (`key_fill_control`) set.
An operator changes them with one SQL statement, `update key_fill_control set duty = 0.125, wal_bytes_per_second = 1048576;`, and the job keeps to the new pace from its next batch, with no restart.
Where `watched_until` of that row holds a time, a program watches the fill and moves the time on. Once the time has passed, the job stops on purpose, and it goes on by itself after that program is repaired or restarted. Empty, the default, asks for no watch.
Before each commit the job checks that the batch changed nothing but keys.
A batch that would change anything else is rolled back, and the job pauses itself with the reason in `stopped_because` of that row, until somebody has repaired the cause and cleared the stop with `envoy-dispatch key-fill clear-stop`.
A step whose statement fails at every try stops the job in the same way.
The [store documentation](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md#key-fill) has the operator's steps, and says what happens while the meaning vector fill runs too.
It starts each table with batches of 64 blocks.
A batch has half the connection's current PostgreSQL `deadlock_timeout` to take its progress-row lock, fill its rows and commit.
The server's `transaction_timeout` bounds that whole span, including time between statements and the commit, rather than giving each statement a new budget.
Before it prepares a statement that fills rows, and again before it runs the statement, the batch sets `statement_timeout` to nine tenths of the time that its transaction has left, so an overrun cancels the statement and keeps the connection.
With less than 10 ms left it sets nothing, because a limit that rounds to 0 would be none.
The fill retries from its committed progress at half the batch size, after a one-second pause.
The first run of a fill statement on a connection takes longer than the later ones, because the server reads its catalog, plans the statement and compiles the triggers.
The kept connection holds all that for the next try, so the fill also ends on a server where the first run alone takes longer than the limit.
Only an overrun between two statements reaches `transaction_timeout`, which closes the connection.
The batch also waits for a lock for a quarter of `deadlock_timeout` at most, so a row that another transaction holds is told from one that does not fit.
When one block does not fit, the fill takes it in row-offset parts, narrowing those parts down to one row if needed.
Each part commits its filled rows and its `stale` and `filled` counts together, while `next_block` stays at the unfinished block.
After a completed block, the step grows toward 64 blocks only when the transaction used less than a third of its time limit, because a batch that took almost half of it would double into a cancellation again and again.
When one row does not fit in eight tries, the job logs an error that names the row by its primary key and says how long the last try ran, and goes on with each table that takes no keys from that row's table, directly or through another one.
One row of `search_items` gets more time, because a new key on a long text rebuilds the word indexes of the whole text: after its first try ran out of time, each later try has 5 seconds, with the same short wait for a lock, and the next row has the usual limit again.
No other table has a longer limit, because a fill that asks for one more lock after such a long time could have a save that waits for the row cancelled as a deadlock, and the fill of `search_items` writes no other table than its progress.
A write that waits for the row gets it in the pause after the try that it met.
A row that another transaction holds is no such row: the job tries it again each second, for about a minute, before it does the same.
The log line lists the tables left out, and the leased job tries them again later.
`graph_tuples`, the largest table, comes last, so an operator can pause the job once every other table is done and fill this one at another time.
Before each batch of that table the job waits until no mark in `session_tuple_marks` is left, which a worker of its own works off, and it logs each minute how many there are.
A walk that found a row to fill is followed by another, and the table is done after a walk that found none.
Where a row takes keys from another row of its table, as a reply does in a direct thread, the fill carries the keys on to the rows that it has already passed, in transactions of their own, so a long thread needs no walk for each reply.
What a crash leaves out there, the next walk finds, because it compares each such row with its source.
Chains of events that name events are short, so the fill carries no keys on there and leaves them to its next walk.

Three steps fill `agent_sessions` before any other table, since other rows take their project from a session.
The first walks `events` and stores a row for each agent session that wrote an entry before it had one, also after the table existed.
The second, `agent_sessions_projects`, gives such a session the project of its earliest entry that notes one which still exists.
It reads the entries of one session in pages, each in a transaction of its own, so a session with very many entries that note no project does not stop it.
Its `filled` counts the sessions that it looked at, and a session whose entries note no project stays without one.
At its end it logs `dispatch: the key fill leaves sessions without a project`: `sessions` counts them, and `wrote_in_the_last_30_days` counts the ones among them that wrote in that time.
The third, `agent_sessions_keys`, fills the keys of the rows themselves.

`key_fills` holds a row for each table, and for each further step over a table a row under the step's name: `next_block`, where the next batch starts; `stale`, the rows filled in this walk; `filled`, the rows filled so far; `unsourced`, the rows whose source is not there or not known; `started_at`, when the step first began; and `done_at`, when it was done.
A server that runs the job stores a row for every step that it knows when it starts, also while the job is paused, so the rows without a `done_at` are what is left to do.
Such a row is no beginning: a step has begun once its row has a `started_at`.
A further step also sets the `started_at` of its table's row, because the triggers of the table ask for that one.
A server of an earlier release leaves the row of a step that it does not know as it is, and does not call the fill done while that row has no `done_at`; a server of the later release fills the step.
A row can name a row that was deleted or is not saved yet, and the fill then marks it.
While nothing is hidden, everybody reads a marked row as before.
Once something is, only a person who sees every project reads it if it is a link, and nobody reads it if it holds words.
If the missing row comes later, its insert takes the mark away and gives the row its keys, where the class list says that a row can be stored before that source (`Late`).
Every other marked row keeps the mark until its next write, as a row that names an issue does.
A row whose source is there but has no key yet never gets a mark.
An entry that names no project, of an agent session that has no row yet, stays without keys until the fill of its table starts, and the fill then gives it the project of its session.
If its session still has no row after that start, a new entry belongs to its session alone.
A vector in `embeddings` of the kind `document` or `comment`, which Dispatch no longer writes, gets a mark too, although its item is there: no rule places such a vector, and it holds words.
The record of a search by an agent session that has no row gets the project `*`, so that once something is hidden only a person who sees every project reads it, and that session.
A row that names a source which nothing knows yet gets no mark and stays without keys, and the fill ends all the same.
`unsourced` counts the marked rows, those records and the rows without keys, but not the rows that took the mark over from their source.
It counts the whole table once `done_at` is set, and until then the blocks that this walk has passed; it is empty for a table whose fill counts none.
Where two tables take keys from each other, it stays empty for the one that is filled first until the other one is done.
Where it is not 0 at the end, the job also logs it, as `rows` in `dispatch: the key fill leaves rows without their source`.
The number stops nothing.
Before the first block of a table, the job commits `started_at` and waits until each transaction of this database that had begun to write by then has ended.
It then waits a second time in the same way, because a row that was written during the first wait can have read its source before the source's first keys were committed.
The server's other databases hold no row of its tables, so their transactions do not count, whether open or prepared.
It holds no lock while it waits, and it waits again after a restart, so a long transaction delays the fill and the fill delays no request.
A process that stops loses at most one uncommitted batch, and the next one repeats any unfinished block from its beginning.
To see what is left, run this as the tables' owner:

```sql
select table_name, next_block, filled, unsourced, done_at from key_fills order by table_name;
```

The job logs `dispatch: key fill` with the table, the step's name in `key_fills`, its rows and its block once a minute, and when a table is done.

### Backfilling the node and tuple store

Before its passes `envoy-dispatch backfill-graph-store` analyzes `node_kind` of `comments`, `document_blocks` and `block_refs` (`TestTheBackfillAnalyzesTheColumnsItsWalksReadBy`): with no statistics of those columns the planner guesses that a fraction of a percent of the rows name no node and reads every such row through a bitmap for each batch instead of one batch through the index.
That analysis has the migration runner's bound, not the role's default: nothing has measured it at production's size, and a failed backfill costs more than a slow analysis.
A block-reference batch's read again under its locks checks each row's block node by that node's key, a subquery Postgres runs for each row (`TestTheHeldBlockRefReadProbesEachRowsBlockNode`): as a join, right after the block pass wrote the block nodes and before any analysis counted them, the plan read every block node once per batch.
Without the four indexes that the command requires, a seeded block pass took 43.9 minutes over 270,529 blocks and 64,460 events, against 20.7 seconds over a tenth of that: repeated full scans made the cost grow with the square of the data.
The block and block-reference walks need ordered indexes because their hash indexes cannot support a key-ordered batch.
If `envoy-dispatch backfill-graph-store` refuses an absent or invalid index, run the statements it prints in one `psql` session with `PGOPTIONS='-c statement_timeout=0'` and no `options` parameter in the URL, which would replace it, one at a time outside a transaction, then run the backfill again.
The command migrates the database before it runs, so by then each index's version is recorded, and the runner applies a recorded version no more: an index the refusal names went missing or invalid after its migration ran (its down file run by hand, or a concurrent build by hand that failed), and no boot builds it again.

A block's parent comes from the document's rendered nesting, which its stored markdown cannot identify for an untyped paragraph.
The backfill therefore leaves placement to block-index reconciliation.
A block can differ in `census --store` until reconciliation drains its document's mark; this alone does not mean the backfill failed.
A kind reads `complete=true` once every row that it counts names its node, so a row whose party the store refuses keeps it `false`; the block and block-reference rows of a document retired before the run reads them stay unnamed, outside `remaining=` and `skipped=`.
The run also marks a document that is not retired and whose `store_version` is below its `version`, because an earlier build deletes the rows of dropped blocks, states nothing and leaves no row to read.
Store debt uses `store_owed_at` rather than a null `version`, so a build that knows only `version` cannot consume that debt without writing the store.

Use the backfill to repair a disagreement between a marked projection row and the store only where the census prints it as the cure, and not for a `missing` comment or block whose row already names a node, or a `missing` block of a retired document: it leaves other marked rows alone, so the census must expose that drift.
Its reads of a document node's state cause and newest statement time distinguish reused addresses and preserve append order in past-time reads; neither supplies replacement projection content.
A block-reference row must stay unmarked while its source node is missing or gone, because marking it would hide its link from both `graph_edges` arms.
The command can be rerun after an interruption or rollback because its markers commit with its writes.
Run it after a roll that crossed its release, then `envoy-dispatch census --store`: no tick does all of this work.
The outbox writes a role's node only when it settles an event that names the role or that it routes to the role.
Run the backfill before you judge a census difference of `kind=role` or `kind=page`.
It exits 1 when a kind prints `skipped=` or `remaining=` above 0.

Raise `refs.BlockIndexMarkingRule` when what a pass or its tick owes changes (which documents a build marks, which comments its tick writes), so a build with an older rule cannot clear newer work.
Block-index event reads stop at the safe horizon because event ids are not commit order and an uncapped cursor can pass an event that is still committing.
Every tick with a proven safe horizon reads its events, also with no other build live, because an earlier build writes rows with no node and sets no mark.
Events also owe the object pass, because that build can hold every period of the shared lease while it serves.
With nothing to write, the object pass took 97 to 190 ms at production's row counts, and at ten times them 0.9 to 1.8 s, with one run of seven at 8.6 s.
The tick takes document revision rows before nodes, matching the block writers' lock order to avoid a cycle.
Use a cursor or backfill horizon only from the same marking rule, because another rule proves only its own work.
The run records its horizon before it reads any row, once every event at or below it is final, so every event that the run cannot have seen is above it.
The document backfill locks the owner and rechecks the row's UUID before writing, so replacing a document at the same address cannot revive its predecessor's node.
A lens records its document's row id, so that no read answers a removed document's lenses, whatever reused its address.
The block scope fill takes the document revision fence before node locks to keep the same order as other block writers.
The comment backfill locks the owner and rereads the row, so that a cached batch skips a comment that another write has marked since it was listed.
Ask and follower batches take owners before ask rows, so they cannot hold an ask row while waiting for a settlement that needs it.
The catch-up rereads later events under the owner's and ask's locks so an older answer cannot overwrite a newer one.

The answered-ask restore excludes the answerer's credit from the version that straddles the answer time, because that credit can come from copying the answer into the document rather than removing the ask.

Run `envoy-dispatch restore-answered-asks --project <KEY> [--dry-run]` for the decisions step's first two phases, which cover every project (a dry run is refused while the first owes rows, and skips the second), and the restore alone, or `envoy-dispatch convert-decisions --project <KEY> [--dry-run]` for restoration and conversion.
Run either from the image that the servers run, once no process of another build is live, and a dry run only once every migration is applied: beside another build the command exits 1.
Give either the server's `DISPATCH_SERVER_URL`, `DISPATCH_SERVED_ORIGINS` and `DISPATCH_FORMER_ORIGINS`, or the versions that it writes lose each reference written as a dashboard URL.
On each issue's line, `declined` counts only the asks that this run declined because a person removed them, so 0 does not show that none was left out, and `removed` the sections deleted because they cite an ask that a person removed.
Exit 1 can mean an issue is waiting for its block index, not that its committed work was lost.
A dry run must disable the document service's compaction queue, since compaction commits in a separate transaction that the dry run cannot roll back.
The restore joins a rowless ask copy to the spec's existing block rather than inserting it again, because settlement would otherwise open a second ask.
The conversion refuses an issue when a section's reading reached no ask block, so removing the section cannot lose that reading.

An eventless conversation upload from a build that writes no node can appear as `missing` in the census until the periodic object pass reaches it.
The orphan sweep leaves a document's block descendants alone because physical removal accepts no stored writing.

### Backfilling the file text of uploaded files

The file text extractor claims the latest owed version first, so that a version inserted during the backfill does not wait for every older file.

