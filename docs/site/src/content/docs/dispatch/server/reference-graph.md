---
title: Reference graph
---
## Reference graph

```bash
DATABASE_URL=postgres://... DISPATCH_SERVER_URL=https://... envoy-dispatch rebuild-refs
```

`rebuild-refs` requires `DISPATCH_SERVER_URL` or `dispatch.serverUrl` in `envoy.json`.
Supply the server's `DISPATCH_SERVED_ORIGINS` and `DISPATCH_FORMER_ORIGINS` too when rebuilding: an omitted served or former origin makes its links, but for a retired document's, disappear from the documents' and posts' own edges (a block's edge stays) until a server with the right origins indexes their documents and posts again, and can lose when a link was first written.
The command clears each document's block-index version but keeps its block rows, so a read that names a block of a document whose newest version `document_indexed_versions` records must still answer it, not `409 BLOCK_INDEX_OWED`, except an issue tree read, which can answer that `409` until the block-index pass, or a write, has indexed the document again.
The Plan view answers that `409` until the block-index pass, or a write, has indexed again the plan of the issue and of each issue below it that the reader sees.

A standing node's location is a `part_of` tuple, so moving it must not change its reference.
Do not pin a message block or a lens finding: neither has a revision number to pin.

A reference can name a direct message, a message on no issue, under any issue key (`dispatch://<issue key>/message/<message id>`), so its key says nothing about who may read it.
Every read that resolves nodes through `refs` must read such a message only as `GET /api/v1/messages/{id}` reads its thread (`refs.Conversations`), and to any other caller treat it as a node it cannot read.

Before applying migration `0032_refs_provenance`, repair each `anchor.artifact_id` in asks or comments that is not a bare UUID with its four hyphens: the migration refuses it.

