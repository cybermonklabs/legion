---
title: Reference graph
parent: dispatch-server
depends_on: [contracts, dispatch-model, dispatch-pmdoc, dispatch-store, dispatch-text]
paths: [packages/envoy/internal/dispatch/refs]
---
Mentions, structural containment, and the typed edges of `graph_edges` — `mentions`, `child_of`, `blocked_by`, `attached_to`, `anchored_to`, `owned_by`, `replies_to`, `followed_by`, plus the `part_of`, `depends_on` and `affects` edges of the architecture model itself. `rebuild.go` is the reconciliation job that rebuilds the graph from the rows it indexes.

Most of refs works inside a caller's transaction, and a write path's reads and writes are two halves the caller runs in its own two phases: `PlanReplace` and `PlanReplaceFrom` read the edges a source holds and plan the change, and `Replacement.Queue`, `ItemIndexing.Queue`, `BlockIndexing.Queue`, `QueueRecordExcerpts` and `ClearExcerpts` put the writes on the caller's write-phase batch (`store.WriteBatch`), so a writer that decides everything first plans in its read phase and writes in its write phase, after the owner's advisory lock it took first. `replaceRefs` runs its plan and its queue back to back as a batch of its own (`store.RunWrite`) for the callers that write nothing else. The background passes open their own transactions and take the owner's lock themselves: `ReindexOwed`, `ReindexScopeSource` and `IndexOwedItemBlocks` read the source under its owner's lock (`readSourceUnderOwner`, `store.LockOwnerAndRead`), plan with no transaction id held, and write their batch, the owed row's delete first where there is one; the pass that writes an item's missing windows, and docs' anchor-block backfill, take the item's owner lock through `LockItemOwner` (`store.LockOwner`). A source with no owner, a direct message, is read with no lock.
Refs imports the store for its advisory owner locks and its write batch, and takes no row lock on an owner table.

An issue's first spec has no stored address while the create checks its block pointers.
Under the project's owner lock, `createIssueFrom` registers the spec's `DocumentAddress` on the ledger, by artifact UUID.
The address holds the `<issue>/spec` reference key, the issue, project, pending parent and canonical `dispatch://` reference.
`pmdoc.CheckIntroducedBlockPointers` refuses pointers that break the rules; `ResolveBlockTargets` looks up their targets using that address without writing the index.
It uses the proposed blocks for a pointer into the writing document and the block index for a pointer into another document.
It reads the block index and checks the missed documents for index debt in one statement, so settlement cannot clear the debt between those reads.
When the index version is null or below the latest version, it resolves any remaining misses from that version's blocks.

After the create commits, `indexOwedDocument` reads the spec's blocks before opening its transaction and resolves its references under the document owner's lock. A self-reference can see the issue and spec rows because the create has committed.
It writes the block index, the links and their excerpts, and the blocks' graph facts together.
For each deferred version of an issue or project document indexed for the first time, `artifact.references_indexed` supplies the `source_seq` for new rows in `refs` and `block_refs` and the `legacy_source_seq` for the block-link tuples.
The block tuples keep the version's original event as their cause (`issue.created` for a new spec).
