---
title: Reference graph
parent: dispatch-server
depends_on: [contracts, dispatch-model, dispatch-pmdoc, dispatch-store, dispatch-text]
paths: [packages/envoy/internal/dispatch/refs]
---
Mentions, structural containment, and the typed edges of `graph_edges` — `mentions`, `child_of`, `blocked_by`, `attached_to`, `anchored_to`, `owned_by`, `replies_to`, `followed_by`, plus the `part_of`, `depends_on` and `affects` edges of the architecture model itself. `rebuild.go` is the reconciliation job that rebuilds the graph from the rows it indexes.

The v1 and v2 references reads load the nodes at the far ends of their edges, and any blocks the edges name, in one batch after the edge read (`resolveEdges`, `resolveNodesWith`).
The loader deduplicates ids by kind and queues one statement per supported kind present, in sorted kind order, through `store.Pool.SendBatchInOneTrip`.
That is one round trip at the present, even on a fresh connection; if there are no supported ends to load, it sends nothing.
A queryer without the one-trip sender runs the same loaders one statement at a time, so the issue reference closure can still apply its remaining time budget before each statement (`api.closureBudget`).

The comment and message loaders select `left(body, 1265)` for the node's body instead of fetching the whole body.
The window (`itemExcerptWindowRunes`) is the 240-rune excerpt, `text.LongestWholeReferenceRunes` (1,024) of lookahead, and one more rune to tell whether the text continues past the lookahead.
`text.HeadRefs` cuts the same excerpt from this window as from the whole body.
The visibility predicate still applies to each loader: `VisibilityArg` binds the acting credential as `json.RawMessage`, so it is sent as JSON rather than `bytea` without a preceding Describe, or as SQL null if the actor proves no author (`graphstore.ActingCredential`).

The document block loader probes `document_blocks.node_id` by equality for one id, or once per id through a lateral join over `unnest` for several, even when the planner cannot see the array's length (`blockNodesAddressed`).
The block and ask anchor loaders use `blockFirstVersion` to find the earliest version with recorded text.
That probe reads only the keys of the partial index `document_block_texts_first_version` and can stop at its first match without fetching the block text (`dispatch-store`).
The selected version then supplies the lookup key for its author and time.

Ask reads queue indexed parts by ask id (`QueueAskPartRows`), and ask and comment threads queue reply blocks by item kind (`QueueReplyBlocks`).
Reply-block and embedding-state queues use the same scans as the sequential readers. Ask parts are read through `QueueAskPartRows` alone and matched against the supplied asks after the batch closes.
A comment read with `include=blocks` also queues the comment node and its block embedding states (`QueueCommentNode`, `QueueBlockEmbeddingStates`).

Most of refs works inside a caller's transaction, and a write path's reads and writes are two halves the caller runs in its own two phases: `PlanReplace` and `PlanReplaceFrom` read the edges a source holds and plan the change, and `Replacement.Queue`, `ItemIndexing.Queue`, `BlockIndexing.Queue`, `QueueRecordExcerpts` and `ClearExcerpts` put the writes on the caller's write-phase batch (`store.WriteBatch`), so a writer that decides everything first plans in its read phase and writes in its write phase, after the owner's advisory lock it took first. `replaceRefs` runs its plan and its queue back to back as a batch of its own (`store.RunWrite`) for the callers that write nothing else. The background passes open their own transactions and take the owner's lock themselves: `ReindexOwed`, `ReindexScopeSource` and `IndexOwedItemBlocks` read the source under its owner's lock (`readSourceUnderOwner`, `store.LockOwnerAndRead`), plan with no transaction id held, and write their batch, the owed row's delete first where there is one; the pass that writes an item's missing windows, and docs' anchor-block backfill, take the item's owner lock through `LockItemOwner` (`store.LockOwner`). A source with no owner, a direct message, is read with no lock. So refs imports the store for its owner locks and its write batch, and its own SQL takes no row lock of an owner table (beside an earlier build, the owner locks it takes lock the owners' rows too: `dispatch-store`).
