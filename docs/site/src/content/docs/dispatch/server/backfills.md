---
title: Backfills
---
### Filling the keys of stored rows

A row of Dispatch belongs to a project or to an owner, which its key columns name.
A migration adds those columns empty, with a trigger that sets them on each later insert, and one background job of the server fills the rows stored before it (`store.FillKeysInBackground`).
The job starts after boot and holds the lease `key-fill`, so one process fills at a time.
On a database that already held rows when the job's control row was made, the job starts paused, and an operator starts it with one statement; on a new database it runs at once.
The release that brings the table `agreements` has two limits for the operator.
Start or continue no key fill until you will not return to a release before it; it is not enough that every server runs it.
If your key fill has begun, let the servers of the release before end its steps `artifact_versions`, `artifacts`, `asks`, `answer_agreements` and `decision_keeps`, and then upgrade: `envoy-dispatch migrate` refuses while one of these five has not ended, and those servers can go on with their fill.
Other steps may still be open.
It keeps to a share of the time and a write-ahead log rate, which `duty` and `wal_bytes_per_second` of the same row (`key_fill_control`) set.
An operator changes them with one SQL statement, `update key_fill_control set duty = 0.125, wal_bytes_per_second = 1048576;`, and the job keeps to the new pace from its next batch, with no restart.
Where `watched_until` of that row holds a time, a program watches the fill and moves the time on.
Once the time has passed, the job stops on purpose, and it goes on by itself after that program is repaired or restarted.
Empty, the default, asks for no watch.
Before each commit the job checks that the batch changed nothing but keys; the counts that the server's triggers add to `embeddings_write_counts` for each write of `embeddings` are no fault.
A batch that would change anything else is rolled back, and the job pauses itself with the reason in `stopped_because` of that row, until somebody has repaired the cause and cleared the stop with `envoy-dispatch key-fill clear-stop`.
A step whose statement fails at every try stops the job in the same way.
[Running the key fill](#running-the-key-fill), below, has the operator's steps, and says what happens while the meaning vector fill runs too.
It starts each table with batches of 64 blocks.
A batch has half the connection's current PostgreSQL `deadlock_timeout`, 500 ms by default, to take its progress-row lock, fill its rows and commit.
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
Until the row is filled, `waits_for` in `key_fill_control` names it too, in a line such as `a row of comments, (12,3) {"id": "…"}, could not finish within half the server's deadlock_timeout; until it is filled, the fill leaves out comments and every table that takes keys from it`.
The log line and `waits_for` leave out each column of a primary key that the role `dispatch_reader` may not read, such as `idempotency_key` in `request_keys`.
That column has one line for each thing that the fill waits for, and `a migration` is another one.
To see what holds the fill, run `select paused, stopped_because, waits_for from key_fill_control;`.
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
The migration that makes a table can also store a row whose `started_at` and `done_at` are the same time, because a new table has no row to fill, and that is no beginning either.
A further step also sets the `started_at` of its table's row, because the triggers of the table ask for that one.
A server of an earlier release leaves the row of a step that it does not know as it is, and does not call the fill done while that row has no `done_at`; a server of the later release fills the step.
A row can name a row that was deleted or is not saved yet, and the fill then marks it.
While row security is off, everybody reads a marked row as before.
Under the row policies, once a project is private, only a person who sees every project reads it if it is a link, and nobody reads it if it holds words.
If the missing row comes later, its insert takes the mark away and gives the row its keys, where the class list says that a row can be stored before that source (`Late`).
Every other marked row keeps the mark until its next write, as a row that names an issue does.
A row whose source is there but has no key yet never gets a mark.
An entry that names no project, of an agent session that has no row yet, stays without keys until the fill of its table starts, and the fill then gives it the project of its session.
If its session still has no row after that start, a new entry belongs to its session alone.
A message to an agent waits in the same way for the agent's row, because it takes the agent's project where it names none, and the message's events wait for the message.
A vector in `embeddings` of the kind `document` or `comment`, which Dispatch no longer writes, gets a mark too, although its item is there: no rule places such a vector, and it holds words.
A search of an agent waits too: until the fill of `search_records` has started, its record has no `maker_key` while no session row names the agent's project.
After that start, the record of a search by an agent session that has no row gets the project `*`, so that once something is hidden only a person who sees every project reads it, and that session.
A row that names a source which nothing knows yet gets no mark and stays without keys, and the fill ends all the same.
In the tables of the command bar such a row is closed instead, because nobody can say what an answer about an issue that an unnamed agent held was made from, or what a run stored before runs noted their sources.
`unsourced` counts the marked rows, those records and the rows without keys, but outside the tables of the command bar not the rows that took the mark over from their source.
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

#### Running the key fill

An empty `watched_until`, the default, is for a small installation where no program is meant to watch the fill, which `update key_fill_control set watched_until = null;` says.
Nothing measures the load of the fill there, and apart from the fill's own checks only a person who sets `paused = true` stops it.
A full member who sees every project reads and writes a row without keys as before, so a paused fill hides nothing while every project is public.
A step that writes the same number of rows in three passes over its table one after another does not stop the fill, but the log names it (`it may never end`): a person has to look at it.

`duty` is the share of its own time that the job spends in batches, from 0.001 to 1 (default `0.25`): the job sleeps at least the batch's duration times (1/duty − 1), and never less than a third of the batch's duration, so a `duty` above 0.75 has no further effect.
`wal_bytes_per_second` is the write-ahead log (WAL) rate that the job paces to, above 0 (default `2097152`, 2 MiB).
WAL is measured for the whole cluster, including other writers.
The meaning vector fill has a duty and a rate of its own, and neither fill knows of the other.
So with both running at their defaults, they can spend up to half of the time in batches and average up to 4 MiB of WAL a second between them.
Where their batches overlap, each also counts the other's WAL and sleeps longer, so both take longer to finish.
Run one at a time where the database has little room.
A batch gives way to the migrations.
The migration runner gets its lock only while the job sleeps between two batches, which is why the job always sleeps for that third.
During the fill the migration runner's log can therefore say that another runner holds the migration lock, and its migration begins a few seconds later.

Start the fill on an existing database only once every server that runs records each session's use, with no older server left, and the triggers of the graph's tables are installed.
A server that records each use registers that in `server_process_session_recording`, so all of them do once this finds no row: `select instance, commit from server_processes p where not exists (select from server_process_session_recording r where r.instance = p.instance and r.session_recording = 1);`.
The record of a session's use comes with the release that brings the fill, and the graph's triggers in a later one.
A session that writes after the fill has read its entries, and before its use is recorded, would stay without a row, and `graph_tuples`, the last table, would stay without its keys.

Do not start the fill between the release that [copies the priorities and the work records into the graph](#the-copy-of-the-priorities-and-the-work-records-into-the-graph) and the moment when `proved_at` of `graph_stores` in `table_copies` holds a time.
The copied rows come with empty key columns.
If the fill ran first, run its steps for `graph_nodes` and `graph_tuples` again afterwards.

Begin a rollback with pausing the fill (`update key_fill_control set paused = true;`), before any older server starts.
A server of the release before this one records no session's use, and one of a later release that has the fill too would go on with it by its own rules.

To run the fill, as the tables' owner:

1. Read `select paused from key_fill_control;` and `select count(started_at) from key_fills where done_at is distinct from started_at;`: the fill has not begun while they say true and 0.
   The query leaves out each step that is recorded as started and ended at one moment, because the fill did not run it.
   The migration of `check_ins` records its own, and the worker records `embedding_issue_sources` and `search_coverage_issues` when it drops their tables with the older search upkeep.

2. If the meaning vector fill is running, pause it with `update meaning_vectors_fill set paused = true;`, which also holds back each partition's first index build.

3. Start the key fill at the pace that the row holds with `update key_fill_control set paused = false;`, or give the pace in the same statement:
   `update key_fill_control set duty = 0.25, wal_bytes_per_second = 2097152, paused = false;`.
   The first batch can start up to five and a half minutes later, when the job next reads the row.

4. Watch the `dispatch: key fill` log, replication lag and free storage, and read `select table_name, next_block, filled, unsourced, done_at from key_fills order by table_name;`.
   To change the pace, for example to half the default, run `update key_fill_control set duty = 0.125, wal_bytes_per_second = 1048576;`.
   It holds from the next batch; a sleep that has begun keeps its length.
   To pause the fill, run `update key_fill_control set paused = true;`.
   Set `paused = false` to go on from the last committed batch.
   If the log says that the watch has ended, repair or restart the program that watches the fill, as above: the fill then goes on by itself.
   If `select stopped_because from key_fill_control;` gives a text, the fill has stopped itself: repair the cause and clear the stop, as above.

5. Once every table has its `done_at`, set `paused = false` on `meaning_vectors_fill` if step 2 paused it.

### Backfilling the node and tuple store

Before its passes `envoy-dispatch backfill-graph-store` analyzes `node_kind` of `comments` and `document_blocks` (`TestTheBackfillAnalyzesTheColumnsItsWalksReadBy`): with no statistics of those columns the planner guesses that a fraction of a percent of the rows name no node and reads every such row through a bitmap for each batch instead of one batch through the index.
That analysis has the migration runner's bound, not the role's default: nothing has measured it at production's size, and a failed backfill costs more than a slow analysis.
Without the four indexes that the command requires, a seeded block pass took 43.9 minutes over 270,529 blocks and 64,460 events, against 20.7 seconds over a tenth of that: repeated full scans made the cost grow with the square of the data.
The walk of the blocks needs an ordered index because its hash index cannot support a key-ordered batch.
If `envoy-dispatch backfill-graph-store` refuses an absent or invalid index, it prints `backfill-graph-store: refused: the index(es) … are absent or invalid` and its remedy, and exits 1 before it writes any node or tuple.
The newest baseline makes each of these indexes, so the background index build of a serving Dispatch process builds none of them again ([Background index builds](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/background-index-builds.md)).
The remedy is to drop an INVALID index of the name, to build the index by its definition in that baseline, and to run the backfill again once the catalog reads the index valid.

A block's parent comes from the document's rendered nesting, which its stored markdown cannot identify for an untyped paragraph.
The backfill therefore leaves placement to block-index reconciliation.
A block can differ in `census --store` until reconciliation drains its document's mark; this alone does not mean the backfill failed.
The newest log line `dispatch: block index` counts those documents as `owed_documents` and gives the age of the oldest as `oldest_owed_age_seconds`; a loop that is only slow logs no error.
A kind reads `complete=true` once every row that it counts names its node, so a row whose party the store refuses keeps it `false`; the block rows of a document retired before the run reads them stay unnamed, outside `remaining=` and `skipped=`.
The run also marks a document that is not retired and whose `store_version` is below its `version`, because an earlier build deletes the rows of dropped blocks, states nothing and leaves no row to read.
Store debt uses `store_owed_at` rather than a null `version`, so a build that knows only `version` cannot consume that debt without writing the store.

Use the backfill to repair a disagreement between a marked projection row and the store only where the census prints it as the cure, and not for a `missing` comment or block whose row already names a node, or a `missing` block of a retired document: it leaves other marked rows alone, so the census must expose that drift.
Its reads of a document node's state cause and newest statement time distinguish reused addresses and preserve append order in past-time reads; neither supplies replacement projection content.
The command can be rerun after an interruption or rollback because its markers commit with its writes.
Run it after a roll that crossed its release, then `envoy-dispatch census --store`: no tick does all of this work.
The outbox writes a role's node only when it settles an event that names the role or that it routes to the role.
Run the backfill before you judge a census difference of `kind=role` or `kind=page`.
It exits 1 when a kind prints `skipped=` or `remaining=` above 0.

Raise `refs.BlockIndexMarkingRule` when what a pass or its tick owes changes (which documents a build marks, which comments its tick writes), so a build with an older rule cannot clear newer work.
Block-index event reads stop at the safe horizon because event ids are not commit order and an uncapped cursor can pass an event that is still committing.
Every tick with a proven safe horizon reads its events, also with no other build live, because an earlier build writes rows with no node and sets no mark.
Events also owe the object pass, because that build can hold every period of the shared lease while it serves.
The object pass runs in a loop of its own, under the lease `object-nodes`: it reads three tables (the issues, the documents and the asks) and every document node to their end, which takes more than a minute at ten times production's rows, and large documents wait for the block index's lease.
For the comments the pass reads no table whole (`graphcensus.writeCommentPass`): it takes the comments naming no node through an index of those alone (`comments_naming_no_node`), and one batch of 200 direct posts a run from a cursor.
One process of a build runs it ten minutes after the build's last pass ended (`block_index_event_cursors.object_nodes_finished_at`), at each tick while another build serves, and once events owe it.
It logs `dispatch: object pass` when it wrote something.
The tick takes document revision rows before nodes, matching the block writers' lock order to avoid a cycle.
Use a cursor or backfill horizon only from the same marking rule, because another rule proves only its own work.
The run records its horizon before it reads any row, once every event at or below it is final, so every event that the run cannot have seen is above it.
The document backfill locks the owner and rechecks the row's UUID before writing, so replacing a document at the same address cannot revive its predecessor's node.
A lens records its document's row id, so that no read answers a removed document's lenses, whatever reused its address.
The block scope fill takes the document revision fence before node locks to keep the same order as other block writers.
The comment backfill locks the owner and rereads the row, so that a cached batch skips a comment that another write has marked since it was listed.

An eventless conversation upload from a build that writes no node can appear as `missing` in the census until the periodic object pass reaches it.
The orphan sweep leaves a document's block descendants alone because physical removal accepts no stored writing.

Release 1, which makes every stored message a comment with the same id, gives its block-index loop a second tick, the moved posts' tick (`docs.Service.ReconcileMovedPosts`).
It marks the copied posts owed their embedding windows (`oweMovedWindows`), 32 at a time in id order from the cursor `moved_posts_copy.windows_cursor`, which is null once every post has been reached.
That tick runs in a process whose roles include `worker`, on the lease connection of the job `block index reconciliation`.
Its lease is its own, `moved-posts`, which the release before never takes, so a process of that release that serves each period of the shared `block-index` lease first does not hold it back.
A tick that marked any logs `dispatch: moved posts` with `windows_owed`, the copied posts it marked.
The block-index tick's window arm and the embedding queue then window and embed an old post as they do any comment.
It marks a group only while no embedding waits and fewer than 32 comments wait for windows, so an issue, document or comment written now waits behind one group at most, and nobody waits for the old posts.
They are done at about one group a minute at best, some 25 hours for 49,000, and on a server whose writes keep the queue filled they can take days.
A group is 32 since a post holds about two windows, so a group's fit in one call of the embedder (96 texts).
A comment whose windows fail each time stays owed, and 32 of those hold the old posts back until they are repaired.
A post whose windows were written since the copy, a deleted post and a post with no issue are passed over.
A deployment with no embedder never empties the queue, so its old posts wait until it has one.
Before any process of release 1 serves, the release pass that copies the moved posts (`moved-posts-copy`) records, once every step of the copy has ended and before it marks the copy done, the block texts of each post that the release before had indexed (`docs.DrainCopiedBlockTexts`).
Where the drain fails, the pass fails and leaves the copy not done, and its next run goes on from the posts still queued.
The store's [rolling-release notes](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md#rolling-releases) give the locks and the record in full.

### The recipients' catch-up pass

A build before this one records no recipients, so this pass (`store.CatchUpRecipients`) writes a row for each session that such a build sent a person's event to: without it, an agent's answers read would not list those items.
It is no release pass, because the build before keeps publishing until the roll ends, and publishes again after a rollback: each process with the role `api` runs it before it serves, and then every 5 seconds for its whole life.
The first boot reads every published event of the types that the answers read lists, and a later one only those after the pass's cursor.
A publish records its transaction's start as `published_at`, not its commit, so the cursor stops short of the oldest open transaction that can update `events`.
That delays no other event's rows: the next passes read the same events again.
An item of such a build is listed within about six seconds of its publish, and until then a read at a past cut can miss it too.
While the start of such a transaction is hidden from Dispatch's database role, the cursor stays where it is and the log says so; the boot still serves.
While no cursor exists, an item whose own publish has such a hidden start waits until a pass can read every start.
A failure of the pass at boot ends the boot, so the build before keeps serving.
A session id longer than 1,905 bytes gets no row, and the pass logs its event.

### Backfilling the file text of uploaded files

The file text extractor claims the latest owed version first, so that a version inserted during the backfill does not wait for every older file.
A version that the release before inserts during a roll has a lane of its own, so it is read at once.
Where a search items worker of the release before takes that version's queue row first, search finds the file only after the roll, and only with `DISPATCH_FILE_SEARCH=all`.
The backlog lane, which reads the files stored before this server started, takes at most 250,000 bytes of text a second, so that it does not hold up other search writes.
It counts only the text that a search reads, at most 64 KiB of each file.
It also stands still while at least `DISPATCH_TEXT_FILL_PAUSE_BACKENDS` other clients of the database are in a transaction, as [the two search fills](/legion/dispatch/running-dispatch/) do, and its log says when such a pause starts and ends.
Only with `DISPATCH_FILE_SEARCH=all` does that lane also bring into the search table each stored text file that the table lacks, a file that another process left out during a roll among them.
Of such files it takes up to 100 at once, with at most 1 MiB of such text together.
So 200,000 files with 5 GB of such text take about six hours on a database that is not busy.

### The version pass

Each process with the `worker` role runs the version pass (`versions.Pass`, the job `version pass`, started by `startVersionPass` in `cmd/dispatch/startup_version_pass.go`), which stores each older version of a document as a delta, `artifact_version_forms.text_form` 2, and repacks the versions stored before it.
The newest version of each document stays whole in `markdown`.
A run of versions with equal text keeps one body, held by the run's highest version, and each other version of the run stores one copy of that text that names the highest version as its base.
Every other older version is a delta against the version after it, but for a whole text kept so that a read of any version reaches one within 15 steps.
A version write still stores a whole row, and each version keeps its stored search vector; the pass changes only how the text is stored, and every version reads back as it did.
Each call first reads the live processes, and a call that finds one with no row in `server_process_version_forms`, a process of a build before `legion-envoy-v42.0.0`, writes nothing.
It logs `dispatch: version pass waits for every live process to read delta rows`, whose `waiting` names each such process, once each time the set of them changes.

The pass works from owed marks, one row of `artifact_version_pass_owed` for each document it owes: each insert of a document version stamps its document's mark, and the sweep marks each stored document once.
A call claims up to 16 owed documents, the oldest mark first, for 5 minutes, and plans at most 64 changes and reads at most 32 MiB of version text to compute deltas.
A change is one version turned into a delta, or the repoint of one run, which counts as one change and updates every member of the run; each document the call reaches gets its first change even where that change passes what is left of either budget.
It writes each document in one transaction under the document's room lock, reads the changed versions back in that transaction, and deletes the mark once the document has no change left; a document whose room another transaction holds, or that a save reached after the call read it, keeps its mark for a later call.
Where it turns a version into a delta, it takes the search upkeep's slot of the document's issue before that lock.
A document whose work an error rolls back is logged by its id and keeps its mark, and its claim lapses after its 5 minutes.

The pass takes no lease and no connection of the lease pool: the claims keep two processes off the same document, so each such process makes its own calls and two of them share the work.
Its first call runs 30 seconds after the boot.
It waits 2 seconds after a call that changed rows or left owed documents that no live claim holds, and 30 seconds after any other call, so that a document whose work failed does not keep every such process polling.

Two settings drive it, each read once at boot:

- `DISPATCH_VERSION_PASS=off` starts no pass, and a process with the `worker` role logs `dispatch: version pass deferred` once; unset or `on` starts it.

- `DISPATCH_TEST_VERSION_PASS_INTERVAL`, a positive Go duration that only [`dispatchd-test`](/legion/dispatch/server/dispatchd-test/) takes, replaces all three waits, the first call's included.

**The first delta row sets how far back a rollback can go.**
From it on, also in the middle of a roll, no build before `legion-envoy-v42.0.0` is a rollback target, since it reads a delta row as a file version.
The [rollback floor](/legion/dispatch/server/processes/#running-more-than-one-process) is above it, so every release that Dispatch may be rolled back to reads delta rows.
A roll from a build before `legion-envoy-v42.0.0` writes that row once every process of that build is replaced.
A roll from `legion-envoy-v42.0.0` or later writes it while both builds serve, about 30 seconds after the first `worker` process starts, and both builds read it.
A deployment that must keep a rollback past `legion-envoy-v42.0.0` open starts every process with `DISPATCH_VERSION_PASS=off` until it no longer needs it.

Never write another text into a stored version by hand: older versions can be deltas on it, and they would no longer read.

The sweep is the row of `artifact_version_pass_sweep`, of which there is one.
While its `finished_at` is null, each call of the pass first makes one call of the sweep: one short transaction, under a lock timeout of 100 ms, that takes the row unless another process holds it, marks owed the next 500 documents after `after_artifact` in id order, moves `after_artifact` to the last of them and adds them to `marked`.
A call of the sweep that finds no document left sets `finished_at`.
The sweep marks and changes nothing else, so a version a build of the previous release writes during a roll, behind the sweep's cursor, is marked by its insert and taken by a later call.

The pass is done for a database once `artifact_version_pass_owed` holds no row and the sweep row's `finished_at` is set.
To read where it stands:

- `select after_artifact, marked, finished_at, left_rows, left_at from artifact_version_pass_sweep`: the sweep's cursor, the documents it has marked, when it finished, and the latest count of the rows the pass still owes with its time.

- `select count(*), count(*) filter (where claimed_until is null or claimed_until < now()) from artifact_version_pass_owed`: the documents still owed, and those that no live claim holds.

- The log line `dispatch: version pass` of each call that changed, marked or failed anything: its `owed_left` counts documents still owed, and its `changed` counts rows.

- The line `dispatch: version pass sweep finished`, once, on the call whose sweep finished, with the documents the sweep marked (`marked`) and the rows the pass still owed then (`left`), counted over every document that holds a whole version below its newest (`versions.Left`).

- The line `dispatch: version pass left` (`rows`), the count that at most one process an hour takes while documents are owed (`versions.CountLeft`), which also writes `left_rows` and `left_at`: before the sweep finishes it counts over every document holding a whole version below its newest, and once the sweep has finished it counts only documents in `artifact_version_pass_owed`.

- `dispatch: version pass could not repack a document`, with `artifact` and the error, for each document whose work an error rolled back; `dispatch: version pass failed`, with the error, for a call that an error stopped outside the work of one document; and `dispatch: version pass could not count the rows it owes` for an hourly count that failed.

`owed_left` counts documents and `left` counts rows: each version the pass would still make a delta, and each member of a run whose base it would still move to the run's highest version.

`envoy-dispatch versions-repack-check --source-url-file <path> --pg-bin <dir> [--documents 100] [--min-versions 10000] [--max-text-bytes 32GiB] [--batch-bytes 16MiB] [--connect-for 30m] [--stop-after 2]` runs the pass over a copy of the documents of a database that hold the most versions, in a PostgreSQL cluster of its own that it makes from the binaries `--pg-bin` names and removes at its end, and compares what each version reads before and after.
Of those documents it copies each one whose text fits within `--max-text-bytes` beside the ones before it, leaves out one whose text would pass it, and goes on to the next.
It resolves `$TMPDIR` once to an absolute path, following symbolic links before each `..`, and uses that physical directory both to find earlier runs and to make its new cluster.
The source's URL names the role that owns the tables or one with `BYPASSRLS`: the command refuses a login that a row policy holds, since a policy leaves rows out of an answer without an error.
At its start it names on standard error directories that a killed run of the same user may have left: `versions-repack-check-` followed by one or more decimal digits under that directory, and `/tmp/vrc-` followed by the same digits where that run had its socket there.
The first can hold document text; inspect each named directory before deleting anything.
It leaves unnamed only an empty directory and one that a running command holds locked; where the server of a named directory may still run, the line says so and gives the reason.
If it cannot search the temporary directory, list one of the same user's earlier-run directories, or look under `/tmp` for the socket of such a run, it refuses with that path and error before making its new cluster.
It reads the source database's URL only from the file `--source-url-file` names, and prints how many documents it copied and how many it left out for size, counts, byte totals, the time to read the oldest version of the longest run of equal versions, and digests, never a version's text.
It reads the source on one connection, in short `SELECT` statements outside any transaction, each read whole before the copy is written: the choice of documents, then each document's versions up to the highest the choice read, in batches of at most `--batch-bytes` of stored bytes.
The stored-byte total includes every variable-size column of the copied version rows, including summaries, authors and task-run maps when the source schema holds them; a row larger than the batch limit is read alone.
It sets nothing on the source's session, so the login's own statement and idle timeouts hold, and it prints how many statements it sent and the longest of them.
On its own cluster it writes the copy and measures it on a session with no `statement_timeout`, `lock_timeout` or `idle_in_transaction_session_timeout`, so neither the copy nor either vacuum is cut at a limit that a setting of the role or the database gives the session there, such as the 30-second `statement_timeout` that the migrations give the role; the pass itself runs on sessions that keep that default, as the server's do.
Before the pass it reads the byte totals after a plain `VACUUM` of `artifacts`, `artifact_versions` and `artifact_version_forms`, which hold only the rows the copy inserted, so that reading rewrites no table and needs no room for a second copy of one.
After the pass it reads them after a `VACUUM FULL` of those tables, which rewrites each one to return to the disk the space the pass freed, and so needs room for a second copy of each table while it rewrites it.
The before total includes the indexes' insertion layout and the tables' free-space and visibility maps; it is not a rewritten-size baseline.
The live byte totals sum the stored markdown and delta column sizes in both readings.
When the source refuses the connection for the login's connection limit, it waits 30 seconds and tries again, until `--connect-for` has passed.
It refuses, before the pass, a copy with a version it cannot read, such as a delta whose base the source wrote after the choice of documents, and names that document and version.
It prints `versions-repack-check: ok` and exits 0 when every version reads the same and no row is left in the old form; otherwise it prints a `versions-repack-check: differs …` line for each version that reads differently, or the rows left in the old form, and exits 1, as it does when the pass stops with work left.

The text the pass removes from `artifact_versions` frees space in the table's TOAST relation.
Postgres reuses that space for the rows written after it, so new versions fill it before the table's files grow again; only a rewrite of the table, such as `VACUUM FULL`, which locks it for its whole run, returns that space to the disk.

### Copying old tables into a new one

Where a new table takes the place of old ones, a release first makes both stand side by side.
Triggers on the old tables copy each new write at its commit.
They leave a text that could take long to the job of the copy, and also each further text of a commit whose copies took more than half a second together.
A commit that fills two new tables has that half second once.
That job also brings over the rows from before the triggers and then compares both places (`store.TableCopyJob`).
The copy of the priorities and the work records has a job of its own, which the next part describes.

| Copy | Triggers on | Job |
| --- | --- | --- |
| `text_links`, each link of a text once | `refs`, `block_refs`, `comment_block_refs`, `ask_block_refs` | `text links copy` |
| `text_editions`, each wording of a comment or a question once | `comment_block_state`, `ask_block_state`, `post_body_history`, `comment_block_texts` | `text editions copy` |

In the release after that, a save writes the new table alone.
Triggers on it then write the same change into the old tables, so a server of the release before reads the same, in the roll and after a rollback.
Before its servers take over, `dispatch migrate` takes the steps that are left of the copy, as the release pass `text-links-copy` does for `text_links`, and `/readyz` names the pass until it has run.
A text that `dispatch migrate` leaves open is copied by the next save of it, before that save reads its links, or by the job.
Once every live server runs that release, the job compares both places again.

Each process with the `worker` role runs the jobs.
A job takes no lease: each of its steps is one short transaction that holds the copy's row of `table_copies`, where the copy goes on from.
`DISPATCH_TABLE_COPIES=off` starts none of them.
The triggers go on then, but each text that they leave to the job waits until a job runs again.

The job fills the new table under the lock that a save of the same text takes, so a save waits for at most one step, and no step holds that lock for 3 seconds.
Then it compares both places, and once a day again.
At the end of each comparison it reads every text that stands as `differs` once more, under that same lock, and takes the mark away if both places are equal by now.
To read where a copy stands, here `text_links`:

- `select copied_at, compared_at, counts from table_copies where copy = 'text_links'`: when the fill ended, when the last comparison ended if it found both places equal, and what the last comparison counted, equal or not.
  `compared_at` is empty from the moment at which a comparison finds a difference or leaves a text out.

- `select why, detail, count(*) from table_copy_open where copy = 'text_links' group by why, detail`: the texts that the new table does not have right yet.

`why` says what happens next.
The job tries a text that is `failed` or `to_build` again every 30 seconds.
A text that ran into the time limit it tries again after ten minutes, and then once an hour.

- `failed`: a trigger met an error, whose code is in `detail`, and the save went on.
  The job still has to copy the text.

- `to_build`: the job still has to copy the text, and `detail` says why.
  For both tables, `locked` is a text that another transaction held during the fill, `moved` one that moved to another issue during the fill, and `slow` one that the fill stopped after 2 seconds, so that no save waits longer for it.
  `commit` is a text of any size whose commit had used the half second for other texts.
  The next two parts name the reasons that only one table has.

- `differs`: the comparison found a difference, and `detail` names the columns, or `missing` for a row that only the old tables have and `left over` for one that only the new table has.
  The job repairs none of these, because a repair would hide the cause.
  Correct the cause first, in a migration that sets those rows to `to_build` and empties `compared_at`.

The log lines `dispatch: a table copy is filled` and `dispatch: a table copy is compared` report each end.
These lines report a failure, with the code of a database error and never its message:

- `dispatch: a step of a table copy failed`: the job waits 30 seconds and goes on from the same place.

- `dispatch: a table copy took too long for a text`: `text` names the text, which stays in `table_copy_open`.

- `dispatch: a table copy could not do texts again`: how many texts one round left for each reason, and the last one of them.
  The reasons `57014` and `held too long` mean a text that takes longer to copy than a save may wait for its lock.
  It stays `to_build`, and the job goes on with the next text.

- `dispatch: a table copy could not compare a text again`: `text` names a text that stands as `differs` and keeps its mark.

#### What stands open in `text_links`, and its counts

A text with more than 2,000 links is `to_build` with the detail `large`, and the job copies it in parts of 2,000 links.
From the second part on, `detail` is `walk` with the place at which the next part begins.
A text with the detail `names` has a link to a part of a question, a part of a comment or a finding of a lens under the kind of the release before, and the copy writes that link again as one to a `block`.

The counts also name what the old tables hold and no reader sees: `block_gone` for links whose block is gone, `node_gone` for those whose node is gone, `fact_taken_back` and `fact_missing` for those whose fact in `graph_tuples` is taken back or missing, and `unknown_text` for rows of `refs` that start at no text.

#### What stands open in `text_editions`, and its counts

The job builds a comment with earlier wordings before it takes the lock, and writes it under the lock.
A text is also `to_build` for one of these reasons:

- `revision`: a comment that had more than one edition before the triggers or got two in one save, or a question that lacks more than 20 editions.

- `parts`: a comment with more than 2,000 parts or a question with more than 100, those that are gone among them.

- `part_made`: a comment with a part that went and came back.

- `correction_id`: a comment with more than 20 wordings since its last edition here.

- `words_event`: a question with more than 300 events.

Any other detail names the column, or the old table, that did not fit the rest of the text, such as `text_sha256`, `part_ids` or `comment_block_texts_owed`.

A comment keeps its mark while no index has read its last edit, and the job builds it after that index.

The log line `dispatch: the old tables do not say every edition of a comment` names the id of a comment that the job built:
`gave_up` counts wordings whose parts it could not place within its limit of steps.
`inexact` is true for a comment made from a message of which the old tables do not say which wording was the first edition, and for a comment with a wording that no index has read, so that the number of an edition can stand at the wording beside it.

`compared_at` is also set where the comparison left out texts as `behind` only.
The counts name what is no difference and still worth a look:

- `lost`: editions of a comment whose words nobody kept.

- `here`: editions of a question whose words no event has, so that the row keeps them.

- `earlier_event`: editions of a question whose words only an event from before the edition has.

- `parts_without_places`: the parts of each edition that has a part whose text does not stand in the words of that edition.

- `times_unknown`: earlier editions of whose time the old tables have nothing left.

- `times_of_an_earlier_save`: present wordings whose time is that of an earlier save with the same words.

- `moved_comments`: comments made from a message, whose first edition has no single time.

- `behind` and `open`: texts left out because their index is not up to date, or because they stand in `table_copy_open`.
  `behind_and_lacking` counts those with an index that is not up to date whose earlier editions the table does not have either.
  While there is one of them, `compared_at` stays empty.

### The copy of the priorities and the work records into the graph

The priorities, and the steps, plans, milestones and attestations of the issues, have tables of their own: `priority_nodes`, `priority_tuples`, `workflow_nodes` and `workflow_tuples`.
Dispatch reads and writes them there, and keeps a copy of every row in `graph_nodes` and `graph_tuples`, where a later release reads them.
Triggers named `graph_store_copy` copy each new write in its own transaction, whichever build makes it.
The job `graph copy` (`graphstore.CopyStores`) of each process with the `worker` role copies the rows from before the triggers.

A node keeps its kind and id.
A fact keeps its number with a distance added: 1,000,000,000,000 for the facts of a priority and 1,500,000,000,000 for those of a work record.
The facts of the graph itself go on from 2,000,000,000,000.

The job works in steps of one short transaction each, and waits while a write waits for a lock that it needs.
A step that keeps the lock of an issue or a priority for 2 seconds is stopped, and the job goes on there with half as many rows at once until that issue or priority is done.
Its row of `table_copies`, `graph_stores`, holds its place, so the next step can come from any process.
It copies the rows by priority and by issue, then the rows that no issue leads to, and compares every row of both sides.
Then it has Postgres read the statistics of both tables of the graph again if it copied a row, and waits for the end of each transaction that was open before its last step.
After that it sets `proved_at` and ends.
Where an old name is a view, as after the release that moves the reads, the job writes nothing and ends.

- `select place, counts, copied_at, compared_at, proved_at from table_copies where copy = 'graph_stores'` shows where it stands.
  `counts` holds the nodes and facts that the job copied, and the differences of its last comparison.

- `select kind, id, detail from table_copy_open where copy = 'graph_stores'` lists the rows that differ, with the names of their columns, at most 100 for each part that it compares.
  Dispatch then logs the error `dispatch: the graph differs from the old stores`, sets no `proved_at`, and an hour later copies what is missing and compares again.
  A row that differs stays as it is until a person or a later build repairs it.

- `dispatch: the copy into the graph goes on` is logged at each part of the work, and `dispatch: a step of the copy into the graph failed` for a step that an error ended, which the job takes again after a minute.

`DISPATCH_TABLE_COPIES=off` starts no such job, and a process with the `worker` role logs `dispatch: table copy deferred`.
The triggers go on.
`DISPATCH_TEST_TABLE_COPY_INTERVAL`, a positive Go duration that only [`dispatchd-test`](/legion/dispatch/server/dispatchd-test/) takes, replaces each wait of the job.

### The search words of document versions

A save stores a document version without its search words, with `search` null in `artifact_versions` and in `document_search`, because most of the time of storing a large version goes into them.
A background step makes them from the version's text right after the save (`document_version_words`).
A search at a past time makes the words of such a version from its text, once it knows that its reader may see the document, and answers as it would with the stored words.
A search of the present is not affected, because its words stand in `search_items`.

Each process with the `worker` role runs two builders that fill in missing words (`search.RunVersionWords`, the job `version words`).
They wake at each commit that appends an event, as a save does, and take the version that waits longest.
A builder makes the words before it locks a row, so neither the document's next save nor another write of the version waits for that.
Each version has a lease of its own for that time (`version-words:<id>`), so two builders never work on one version, in one process or in two.
The version pass leaves a document alone while an older version of it waits for its words.

A version whose words cannot be made is logged with its number and its document (`dispatch: make the search words of a document version`).
The builder leaves it out and tries it again after one second, then after longer waits up to one minute, while the other versions go on.

A save leaves the words out only while `document_version_words_may_wait()` says so: fewer than 200 versions with less than 3 MB of text wait, and none of them waits longer than 5 seconds.
So where the step is stopped or too slow, saves get slower, and a search at a past time still has little text to make words from.
The check reads what waits before the save, and a version holds at most 1 MiB of text.
So one save can bring the waiting text to 4 MB, and of several saves at the same moment each can add its version.
A save that makes the words of its version itself logs `dispatch: a save made the search words of its version itself, because too many document versions wait for theirs`, with the document, the version and its bytes.
While saves do so, a builder logs once a minute `dispatch: too many document versions wait for their search words, so each save makes its own until they are made`, with the number of versions, their bytes and the time of the oldest.

To read what waits: `select count(*), sum(octet_length(markdown)), min(created_at) from artifact_versions where search is null and mime is null`.
