---
title: Backfills
---
### Backfilling the node and tuple store

Before its passes `envoy-dispatch backfill-graph-store` analyzes `node_kind` of `comments`, `document_blocks` and `block_refs` (`TestTheBackfillAnalyzesTheColumnsItsWalksReadBy`): with no statistics of those columns the planner guesses that a fraction of a percent of the rows name no node and reads every such row through a bitmap for each batch instead of one batch through the index.
That analysis has the migration runner's bound, not the role's default: nothing has measured it at production's size, and a failed backfill costs more than a slow analysis.
A block-reference batch's read again under its locks checks each row's block node by that node's key, a subquery Postgres runs for each row (`TestTheHeldBlockRefReadProbesEachRowsBlockNode`): as a join, right after the block pass wrote the block nodes and before any analysis counted them, the plan read every block node once per batch.
Without the four indexes that the command requires, a seeded block pass took 43.9 minutes over 270,529 blocks and 64,460 events, against 20.7 seconds over a tenth of that: repeated full scans made the cost grow with the square of the data.
The block and block-reference walks need ordered indexes because their hash indexes cannot support a key-ordered batch.
If `envoy-dispatch backfill-graph-store` refuses an absent or invalid index, it prints `backfill-graph-store: refused: the index(es) … are absent or invalid` and its remedy, and exits 1 before it writes any node or tuple.
The command migrates the database and raises event ids before it runs, so by then each index's version is recorded: an index the refusal names is owed, its marked build recorded without its build on a table above 64 MiB, cut short, failed, or dropped since its migration ran (its down file run by hand).
The remedy is the background index build of a serving Dispatch process, which drops an INVALID index of the owed name and builds the index by its migration's own statement ([Background index builds](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/background-index-builds.md)); run the backfill again once the catalog reads the index valid.
No statement is run by hand, which would race that build.
An index owed for more than six hours writes `dispatch: an index build is overdue` in every process, and a build that fails for good writes `dispatch: an index build failed`.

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
Those times include a whole read of the messages, which this build's pass does not make, and leave out the comments.
For the comments the pass reads no table whole (`graphcensus.writeCommentPass`): it takes the comments naming no node through an index of those alone (`comments_naming_no_node`), and one batch of 200 direct posts a run from a cursor.
The tick takes document revision rows before nodes, matching the block writers' lock order to avoid a cycle.
Use a cursor or backfill horizon only from the same marking rule, because another rule proves only its own work.
The run records its horizon before it reads any row, once every event at or below it is final, so every event that the run cannot have seen is above it.
The document backfill locks the owner and rechecks the row's UUID before writing, so replacing a document at the same address cannot revive its predecessor's node.
A lens records its document's row id, so that no read answers a removed document's lenses, whatever reused its address.
The block scope fill takes the document revision fence before node locks to keep the same order as other block writers.
The comment backfill locks the owner and rereads the row, so that a cached batch skips a comment that another write has marked since it was listed.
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

Release 1, which makes every stored message a comment with the same id, gives its block-index loop a second tick, the moved posts' tick (`docs.Service.ReconcileMovedPosts`).
It marks the copied posts owed their embedding windows (`oweMovedWindows`), 32 at a time in id order from the cursor `moved_posts_copy.windows_cursor`, which is null once every post has been reached.
That tick runs in a process whose roles include `worker`, on the lease connection of the job `block index reconciliation`.
Its lease is its own, `moved-posts`, which the release before never takes, so a process of that release that serves each period of the shared `block-index` lease first does not hold it back.
A tick that marked any logs `dispatch: moved posts` with `windows_owed`, the copied posts it marked.
The block-index tick's window arm and the embedding queue then window and embed an old post as they do any comment.
It marks a group only while no embedding waits and fewer than 32 comments wait for windows, so an issue, document or comment written now waits behind one group at most, and the old posts, which nobody waits for, are done at about one group a minute, some 15 hours for 30,000.
A group is 32 since a post holds about two windows, so a group's fit in one call of the embedder (96 texts).
A comment whose windows fail each time stays owed, and 32 of those hold the old posts back until they are repaired.
A post whose windows were written since the copy, a deleted post and a post with no issue are passed over.
A deployment with no embedder never empties the queue, so its old posts wait until it has one.
Before any process of release 1 serves, the release pass that copies the moved posts (`moved-posts-copy`) records, once every step of the copy has ended and before it marks the copy done, the block texts of each post that the release before had indexed (`docs.DrainCopiedBlockTexts`).
Where the drain fails, the pass fails and leaves the copy not done, and its next run goes on from the posts still queued.
The store's [rolling-release notes](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md#rolling-releases) give the locks and the record in full.

### Backfilling the file text of uploaded files

The file text extractor claims the latest owed version first, so that a version inserted during the backfill does not wait for every older file.
A version that the release before inserts during a roll has a lane of its own, so it is read at once.
Where a search items worker of the release before takes that version's queue row first, search finds the file only after the roll.
The backlog lane, which reads the files stored before this server started, pauses 30 s for each MiB of text so that it does not hold up other search writes; with thousands of files it takes days.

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
The [rollback floor](/legion/dispatch/server/processes/#two-builds-at-once) is above it, so every release that Dispatch may be rolled back to reads delta rows.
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
