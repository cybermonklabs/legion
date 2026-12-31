---
title: Reference graph
---
## Reference graph

For task-form plan selection, `needs` can name an issue, a selected document task by block reference, or a task in a selected documentless plan.
For example, `dispatch://ACME-2/tasks/default/build` names `default/build` from `GET /api/v2/issues/ACME-2/workflow`.
Dispatch checks that the target is visible and present when the need is added.
If a selected plan later removes the named task, the need keeps waiting for the original key.

```bash
DATABASE_URL=postgres://... DISPATCH_SERVER_URL=https://... envoy-dispatch rebuild-refs
```

`rebuild-refs` requires `DISPATCH_SERVER_URL` or `dispatch.serverUrl` in `envoy.json`.
Supply the server's `DISPATCH_SERVED_ORIGINS` and `DISPATCH_FORMER_ORIGINS` too when rebuilding: an omitted served or former origin makes its links, but for a retired document's, disappear from the documents' and posts' own edges (a block's edge stays) until a server with the right origins indexes their documents and posts again, and can lose when a link was first written.
The command clears each document's block-index version but keeps its block rows, so a read that names a block of a document whose newest version `document_indexed_versions` records must still answer it, not `409 BLOCK_INDEX_OWED`, except an issue tree read, which can answer that `409` until the block-index pass, or a write, has indexed the document again.
The Plan view answers that `409` until the block-index pass, or a write, has indexed again the plan of the issue and of each issue below it that the reader sees.

A standing node's location is a `part_of` tuple, so moving it must not change its reference.
Do not pin a message block or a lens finding: neither has a revision number to pin.

Leave `default_query_exec_mode` out of the server's `DATABASE_URL`, or set it to `cache_statement`, pgx's default: under any other mode, the Referenced by count (`GET /api/v2/reference-row-count` and its `/api/v1` form) is planned again on every request, not once for each connection.

## Version indexing

A write's version index uses the rendering's complete block-offset view.
It compares stored rows in one scan and retains rows for changed, new, restored or unnamed blocks rather than copying every stored row.
The block-index reconciliation, and a write that finds the index owed, read the whole stored index instead.
A sparse version's typed nodes and block pointers come from the rendering's complete source facts, so an untouched typed block keeps its own attribute values and is neither decoded nor parsed again from its Markdown.
The first rendered holder of a repeated id remains that id's node.
A block's authored position counts those nodes, not every repeated offset.
An insert or move can therefore change the stored positions of unchanged siblings, and those rows must be placed too.

Indexes queued earlier in the same transaction are authoritative over stored rows.
A later pass reads their text changes, deletions, parent tuples and positions before comparing its version.
Restoring an id deleted earlier in that transaction writes its row afresh.
A partial index checks its retained offset-id permutation before answering that an untouched node exists; an absent id is not an untouched node.

Mention resolution revisits each top-level block that changed, holds an indexed link, or writes a possible reference.
An unchanged bare issue key or `#id` can resolve for the first time at a later version.
Scanning only changed or previously linked blocks would lose that reference.
The index enumerates address and unresolved bare candidates once, then selects them with ascending block ranges instead of parsing each selected block again.
Resolution shares one whole-document code-context read, batches bare issue lookups, and retains whole-document offsets.
If references lie outside the listed blocks, a block boundary cuts a candidate, or the blocks do not account for the document's held references, the index resolves its complete candidate scan.

An owed block index is not paid by indexing the touched blocks alone.
The write prepares the complete version and indexes it whole, or defers it and leaves the debt for reconciliation.
The revision fence and the captured schema still decide whether a pass can publish its index and clear debt.

Before applying migration `0032_refs_provenance`, repair each `anchor.artifact_id` in asks or comments that is not a bare UUID with its four hyphens: the migration refuses it.

