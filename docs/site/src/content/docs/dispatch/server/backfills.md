---
title: Backfills
---
### Backfilling the node and tuple store

Before its passes `envoy-dispatch backfill-graph-store` analyzes `node_kind` of `comments`, `document_blocks` and `block_refs` (`TestTheBackfillAnalyzesTheColumnsItsWalksReadBy`): with no statistics of those columns the planner guesses that a fraction of a percent of the rows name no node and reads every such row through a bitmap for each batch instead of one batch through the index.
A block-reference batch's read again under its locks checks each row's block node by that node's key, a subquery Postgres runs for each row (`TestTheHeldBlockRefReadProbesEachRowsBlockNode`): as a join, right after the block pass wrote the block nodes and before any analysis counted them, the plan read every block node once per batch.
The run refuses to start, naming each, while any of the four indexes its reads go through is absent or invalid (`graphcensus.BackfillIndexes`, `TestTheBackfillRefusesToRunWithoutItsIndexes`, `TestTheBackfillRefusesToRunOverAnInvalidIndex`): it prints `backfill-graph-store: refused: the index(es) … are absent or invalid`, then the statements that build each one again by hand, and exits 1, before it writes anything.
The command migrates the database before it runs, so by then each index's version is recorded, and the runner applies a recorded version no more: an index the refusal names went missing or invalid after its migration ran (its down file run by hand, or a concurrent build by hand that failed), and no boot builds it again.
The remedy is the printed statements, run with `psql` one a line, each on its own outside a transaction as `psql`'s default autocommit runs them: a `set search_path` to the schema the tables are in, a `drop index concurrently if exists` of an index that stands invalid (its migration's `create … if not exists` would leave it as it is), and the migration's own `create index concurrently if not exists …`; then run the backfill again.

A block's parent is the one fact it does not write.
The parent is the nesting of the rendered version, which no column of `document_blocks` holds, and the version's stored markdown cannot give it either, since a paragraph's id is no part of that text; only the server renders the document the ids belong to.
So the run marks each document it touched, and the reconciliation's index pass writes every block's node, its `part_of` tuple and `parent_block_id`, which is that column's one writer, and clears the mark.

The command is safe to run again at any time, after a rollback as well.
It migrates the database first, as the other backfills do, and exits 1 when it skipped a row or left one naming no node.

### Backfilling the file text of uploaded files

**The file text extractor** (`api.RunFileTextExtractor`, `store.ExtractFileTexts`) writes the file text of each uploaded file's latest version that no upload wrote (`file_text`, the [store documentation](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md)): each file of an issue or a project stored before migration `20261224024627`, read once after the deploy, and each version the release before this one inserts during a roll; a file an agent's conversation owns has no file text.
It runs in every process with no lease, every second, at once again while a batch of 16 rows (`store.FileTextBatch`) comes back full.
Each batch claims its owed rows in one statement, latest owed first (`owed_at`), so a version inserted during the backfill waits for one batch and the backfill reads the files stored before the migration newest first, by the time their latest version was created, `for update skip locked`, setting `claimed_at`, so no other batch takes them for a minute; then, holding no transaction and no connection, it reads each version's bytes from its row, or from the file store by the row's hash, and writes the result only while the row still owes that version.
A lease would hold one connection for the whole pass while it waits on the bucket: one of the shared pool's, which every request reads through, or one more of the lease pool's in every process.
A row whose bytes it cannot read (no bytes in the row and no file store, an object missing or of the wrong size, a failed read, or a read of the file store past 50 seconds) stays owed, and after its nth failed read it is read again after 2^(n-1) minutes (1, 2, 4 and so on), at most a day (`file_text.failures`, which a new version resets); its first failure is logged at ERROR and each later one at WARN (`dispatch: the file text extractor could not read a file version's bytes; it stays owed and is read again after its backoff`, with `failures`).
A batch whose claim or write fails is logged at ERROR (`dispatch: a file text extractor batch failed; its claimed rows are claimed again once their claim lapses`).

