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
Do not pin a lens finding: it has no revision number to pin.
A block reference in a message's form takes no pin either (`400 INVALID_REFERENCE` on a route, no reference in text, `parseBlock` in `text/refs.go`): to pin a block of a message, cite it as its comment's, `dispatch://KEY/comment/<id>#b-<id>@v<N>`.
A link that names a message's block, `message/<uuid>#<id>` under the kind `message_block`, reads as the comment's block of the same id, answered under the address it was asked by (`loadMovedPostBlockNodes`, `refs/item_block_nodes.go`).
An edge that starts at a message or at one of its blocks is its comment's edge again, which a read answers from the comment, and an edge that ends at either is the comment's or its block's (`releaseOneEdge` and `movedPostEnds`, `refs/graph.go`).
Every stored message is a comment with the same id, so `rebuild-refs` reads it as that comment, whose references come from its own text.

Before applying migration `0032_refs_provenance`, repair each `anchor.artifact_id` in asks or comments that is not a bare UUID with its four hyphens: the migration refuses it.

