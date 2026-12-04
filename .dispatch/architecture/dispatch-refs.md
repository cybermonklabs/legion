---
title: Reference graph
parent: dispatch-server
depends_on: [contracts, dispatch-model, dispatch-pmdoc, dispatch-store, dispatch-text]
paths: [packages/envoy/internal/dispatch/refs]
---
Mentions, structural containment, and the typed edges of `graph_edges` — `mentions`, `child_of`, `blocked_by`, `attached_to`, `anchored_to`, `owned_by`, `replies_to`, `followed_by`, plus the `part_of`, `depends_on` and `affects` edges of the architecture model itself. `rebuild.go` is the reconciliation job that rebuilds the graph from the rows it indexes.

Most of refs works inside a caller's transaction, and a write path's reads and writes are two halves the caller runs in its own two phases: `PlanReplace` and `PlanReplaceFrom` read the edges a source holds and plan the change, and `Replacement.Queue`, `ItemIndexing.Queue`, `BlockIndexing.Queue`, `QueueRecordExcerpts` and `ClearExcerpts` put the writes on the caller's write-phase batch (`store.WriteBatch`), so a writer that decides everything first plans in its read phase and writes in its write phase, after the owner's advisory lock it took first. `replaceRefs` runs its plan and its queue back to back as a batch of its own (`store.RunWrite`) for the callers that write nothing else. The background passes open their own transactions and take the owner's lock themselves: `ReindexOwed`, `ReindexScopeSource` and `IndexOwedItemBlocks` read the source under its owner's lock (`readSourceUnderOwner`, `store.LockOwnerAndRead`), plan with no transaction id held, and write their batch, the owed row's delete first where there is one; the pass that writes an item's missing windows, and docs' anchor-block backfill, take the item's owner lock through `LockItemOwner` (`store.LockOwner`). A source with no owner, a direct message, is read with no lock. So refs imports the store for its owner locks and its write batch, and its own SQL takes no row lock of an owner table (beside an earlier build, the owner locks it takes lock the owners' rows too: `dispatch-store`).

`ReplyBlocks` reads the block and the reply's issue key in one query. The issue key alone identifies the owner of an issue reply.
For a comment reply with no issue key and a non-null artifact ID, the query reads the artifact's project and slug by ID.
The `LEFT JOIN LATERAL` uses `LIMIT 1` to prevent a hash join that reads the whole artifact table.
Without a matching artifact, project and slug default to empty strings. Message replies do not join an owner table.
