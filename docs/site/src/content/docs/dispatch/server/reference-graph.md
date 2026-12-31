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

An issue's references are read one list at a time.
`GET /api/v2/issues/{key}/references?relation=links` lists the nodes that the issue's own content links to, and `relation=linked_from_only` lists the nodes that link to the issue or to its content and that the content does not link to.
On each row, `also_references` says whether the links go both ways.
`GET /api/v2/issues/{key}/reference-counts` answers the totals of those two lists, as `links` and `linked_from_only`, with no rows.
`GET /api/v2/reference-node?to=<dispatch ref>` answers one node without its edges: the `node` that `GET /api/v2/references?to=` answers.
A node that the reader may not see is in no list and in no total, and its own address answers `404`, as an address that nothing has does.

Leave `default_query_exec_mode` out of the server's `DATABASE_URL`, or set it to `cache_statement`, pgx's default: under any other mode, the Referenced by count (`GET /api/v2/reference-row-count` and its `/api/v1` form) is planned again on every request, not once for each connection.

Before applying migration `0032_refs_provenance`, repair each `anchor.artifact_id` in asks or comments that is not a bare UUID with its four hyphens: the migration refuses it.

