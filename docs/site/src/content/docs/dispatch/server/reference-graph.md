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

<<<<<<< base
Before applying migration `0032_refs_provenance`, repair each `anchor.artifact_id` in asks or comments that is not a bare UUID with its four hyphens: the migration refuses it.
||||||| f6f9f244
A kept comment list (`GET /api/v1/issues/{key}/comments`, `GET /api/v1/artifacts/{id}/comments` and their `/api/v2` pages) and a kept page of an issue's events are each one caller's own:
the ETag hashes the caller's credential (`refs.VisibilityArg`) beside the list's watermark, or, for a page of events, the evidence of every input of each listed text's document, read in the validator's own statement (`refs.ScopeEvidenceByKind`): each comment of its reply chain, an intermediate reply its caller may not see included, the document it names, the ask it replies to, its issue's spec, and the newest visibility record of each of those nodes.
A comment list's watermark moves with every write of those inputs: the store's triggers mark each comment whose document the write decides (migration [`20261221224053_comment_list_scope_marks`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/migrations/20261221224053_comment_list_scope_marks.up.sql)), so the validator of a list and of each page of it reads no comment, and a `304` costs the same at any length.
So an ETag one reader was given is answered neither `304` nor the bytes kept for that reader when another sends it, and a visibility change written with no event still moves the ETag.
The rows a process keeps between builds of a comment list are no one reader's: each build reads again the comments marked since the kept list, and each kept row whose documents another reader may read otherwise (`refs.CommentScopesReaderBound`) that a build for another reader made, so a row is answered to a reader only once that reader's document for it has been read, and nothing else is read for its document.
At a past time a page reads its rows as they stood and each document's visibility as it stands now (`asof.CutReadTables`).
=======
A kept comment list (`GET /api/v1/issues/{key}/comments`, `GET /api/v1/artifacts/{id}/comments` and their `/api/v2` pages) and a kept page of an issue's events are each one caller's own:
the ETag hashes the caller's credential (`refs.VisibilityArg`) beside the list's watermark, or, for a page of events, the evidence of every input of each listed text's document, read in the validator's own statement (`refs.ScopeEvidenceByKind`): each comment of its reply chain, an intermediate reply its caller may not see included, the document it names, the ask it replies to, its issue's spec, and the newest visibility record of each of those nodes.
A comment list's watermark moves with every write of those inputs: the store's triggers mark each comment whose document the write decides (migration [`20261221224053_comment_list_scope_marks`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/migrations/20261221224053_comment_list_scope_marks.up.sql)), so the validator of a list and of each page of it reads no comment, and a `304` costs the same at any length.
So an ETag one reader was given is answered neither `304` nor the bytes kept for that reader when another sends it, and a visibility change written with no event still moves the ETag.
The rows a process keeps between builds of a comment list serve every full member who sees the same projects, and a limited member has rows of their own.
Each build reads again the comments marked since the kept list, and each kept row whose documents another reader may read otherwise (`refs.CommentScopesReaderBound`) that a build for another reader made, so a row is answered to a reader only once that reader's document for it has been read, and nothing else is read for its document.
At a past time a page reads its rows as they stood and each document's visibility as it stands now (`asof.CutReadTables`).
>>>>>>> source

