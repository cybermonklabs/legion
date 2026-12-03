---
title: Reference graph
parent: dispatch-server
depends_on: [contracts, dispatch-model, dispatch-pmdoc, dispatch-store, dispatch-text]
paths: [packages/envoy/internal/dispatch/refs]
---
Mentions, structural containment, and the typed edges of `graph_edges` — `mentions`, `child_of`, `blocked_by`, `attached_to`, `anchored_to`, `owned_by`, `replies_to`, `followed_by`, plus the `part_of`, `depends_on` and `affects` edges of the architecture model itself. `rebuild.go` is the reconciliation job that rebuilds the graph from the rows it indexes.

Most of refs works inside a caller's transaction, and a write path's reads and writes are two halves the caller runs in its own two phases: `PlanReplace` and `PlanReplaceFrom` read the edges a source holds and plan the change, and `Replacement.Queue`, `ItemIndexing.Queue`, `BlockIndexing.Queue`, `QueueRecordExcerpts` and `ClearExcerpts` put the writes on the caller's write-phase batch (`store.WriteBatch`), so a writer that decides everything first plans in its read phase and writes in its write phase, after the owner's advisory lock it took first. `replaceRefs` runs its plan and its queue back to back as a batch of its own (`store.RunWrite`) for the callers that write nothing else. The background passes open their own transactions and take the owner's lock themselves: `ReindexOwed`, `ReindexScopeSource` and `IndexOwedItemBlocks` read the source under its owner's lock (`readSourceUnderOwner`, `store.LockOwnerAndRead`), plan with no transaction id held, and write their batch, the owed row's delete first where there is one; the pass that writes an item's missing windows, and docs' anchor-block backfill, take the item's owner lock through `LockItemOwner` (`store.LockOwner`). A source with no owner, a direct message, is read with no lock.
Refs imports the store for its advisory owner locks and its write batch, and takes no row lock on an owner table.

An issue's first spec has no stored address while the create plans its index.
Under the project's owner lock, `createIssueFrom` registers the pending issue key and the spec's `DocumentAddress` on the ledger, by artifact UUID.
The address holds the `<issue>/spec` reference key, the issue, project, pending parent and canonical `dispatch://` reference.
`docs.addressOfDocument` reads that address for pointer checks and indexing, and `refs.Pending` lets a self-reference resolve before either row exists.

Before the transaction, `docs.Service.PrepareIssueSeed` scans the rendered text with `text.PrepareMentions`, even when the seed exceeds the inline block bound.
Within that bound, `PrepareBlockIndex` also prepares block digests, excerpts, pointer pairs and the blocks that hold each candidate mention.
Before the project's owner lock, `ReadIssueSeedReferences` resolves the candidates for the version's writer with `Reader.ResolveMentions`, without rescanning the text.
Under that lock it reads again only the issues of the create's own project, and their primary specs, that the first read did not find, since one of them can commit before the lock is granted.
`ResolveBlockTargets` reads pointer targets for validation at the pending address.
For a new spec no row of its block index can exist yet, so `PlanBlocks` plans the prepared block facts and resolved links against an empty index and reads no stored one; it reads only the block parents, by address, in one batch with those remaining targets.
The write phase records the resulting edges in the same transaction as the new issue and spec.
