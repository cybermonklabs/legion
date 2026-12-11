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
