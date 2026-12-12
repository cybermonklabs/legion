---
title: Proof document service
parent: dispatch-documents
depends_on: [contracts, dispatch-duty, dispatch-events, dispatch-model, dispatch-platform, dispatch-pmdoc, dispatch-refs, dispatch-store, dispatch-text]
paths: [packages/envoy/internal/dispatch/docs]
---

Live mutation and edit-batch callbacks run inside `crdt.Doc.Speculate`, which already holds the
document's write lock. Pass the callback a `*crdt.Transaction`, never the document handle or a
nested transaction wrapper. Use `txn.GetXmlFragment` and `rewriteInTransaction` to read and change
that state. `rewriteLive` starts its own transaction and is only for callers outside a speculation,
such as settlement and block-id backfill.

A version comparison reads the old markdown only if its byte length can match the rendering or its renderer stamp requires reading it again.
A later comparison that needs text requests it explicitly.
The room's held rendering can also supply the previous text for a named-version diff when its length and SHA-256 match the stored version.
When a new version commits, the room releases the previous latest version's re-read rendering.
The approved-version slot is independent and stays cached while an approval names it.
A text-only read of a current resident room borrows its markdown without building the block paths and tokens that a blocks read needs.
A layout flagged as refused by the transaction reader still takes the ordinary read path, preserving that reader's refusal.

A version insert can send only a changed byte run when the stored previous version matches the rendering the transaction read.
Postgres applies `overlay` to `convert_to(markdown, 'UTF8')`, not to text: Go's splice positions count bytes, while text `overlay` positions count characters.
The changed run starts and ends on UTF-8 boundaries.
Other inserts send the complete markdown as their last parameter, so encoding later parameters cannot grow a buffer holding the document.

Sparse fragment parses use the rendering layout's staged-element records for untouched blocks.
They read changed blocks from the current tree, so deleting the last holder also removes permission to write that staged element.

Derived block indexing trusts unchanged parent projections only while this build's graph statement is current and no backfill mark remains.
A drain or stale statement verifies every parent against the graph in the derived row scan, retaining only mismatches for the parent planner.
The planner also compares every answered reading on those passes, since its graph parent can be an ask rather than its projected block.
Without that scan, a drain compares every parent in the planner.
An ordinary current-index pass compares only blocks the version changed or moved, and readings whose ask block it changed.

A sparse batch fills its input blocks while resolving operations.
An edit fills a sparse block before an operation addresses its id, including an `into` target.
Compare inserted block ids with that filled input, not a snapshot of the ids taken before resolution.
Database-backed table-anchor checks run before a mutation, with their snapshots verified inside it.
A failed sparse batch classifies schema errors against the restored input, so its refusal matches a whole-tree operation.
Once the batch has finished its input comparisons, its retained tree rebases stand-in indexes to the state it wrote, so later version-block reads address that state rather than the input.
Whole reads inside a speculation use the ordinary lock-free document reader, so text embeds and schema refusals are judged by the same rules as reads outside a transaction.
Strict-reader refusals are recorded with each flagged block at load or commit and follow that block through splices.
Conditional ID repair takes the first cached refusal in current document order; it does not reread the document to classify the refusal.
The incremental updater records lost text in its touched blocks.
When refused transaction content requires the whole updater, the loss record includes all text that updater actually inserts, including text it rewrites in a block no operation named.
Kept blocks retain their Yjs items when an edit inserts or deletes earlier blocks, so a concurrent deletion can land beside the batch without removing text the batch authored.

An ask strip over a whole tree uses the tree's top-level holders.
Rendered block offsets omit empty paragraphs and cannot number those holders.

Document writes commit their durable markdown, authors, update cursors and render stamps without building display-tree cache rows.
The API's shared display reader builds a missing tree from the markdown it answers, in the requested display mode, and retains its existing read-miss store.
Comments and other stored-text writers still store their trees after their own commits.
