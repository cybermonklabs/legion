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

A version comparison reads the old markdown only if its byte length can match the rendering
or its renderer stamp requires reading it again. A later comparison that needs text requests it
explicitly. The room's held rendering can also supply the previous text for a named-version diff
when its length and SHA-256 match the stored version.
When a new version commits, the room releases the previous latest version's re-read rendering.
The approved-version slot is independent and stays cached while an approval names it.
A text-only read of a current resident room borrows its markdown without building the block
paths and tokens that a blocks read needs. A layout flagged as refused by the transaction
reader still takes the ordinary read path, preserving that reader's refusal.

A version insert can send only a changed byte run when the stored previous version matches the
rendering the transaction read. Postgres applies `overlay` to `convert_to(markdown, 'UTF8')`,
not to text: Go's splice positions count bytes, while text `overlay` positions count characters.
The changed run starts and ends on UTF-8 boundaries. Other inserts send the complete markdown as
their last parameter, so encoding later parameters cannot grow a buffer holding the document.
