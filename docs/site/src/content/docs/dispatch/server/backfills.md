---
title: Backfills
---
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
Run it after a roll that crossed its release, and after a rollback and back, then `envoy-dispatch census --store`: no tick does all of this work.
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

