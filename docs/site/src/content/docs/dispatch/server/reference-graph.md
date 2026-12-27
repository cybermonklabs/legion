---
title: Reference graph
---
## Reference graph

```bash
DATABASE_URL=postgres://... envoy-dispatch rebuild-refs
```

`rebuild-refs` requires `DISPATCH_SERVER_URL` or `dispatch.serverUrl` in `envoy.json`.
Supply the server's `DISPATCH_SERVED_ORIGINS` and `DISPATCH_FORMER_ORIGINS` too when rebuilding: an omitted served or former origin makes its links disappear from the graph.

A standing node's location is a `part_of` tuple, so moving it must not change its reference.
Do not pin a message block or a lens finding: neither keeps the revisions needed to read an earlier state.

Before applying migration `0032_refs_provenance`, repair any non-UUID `anchor.artifact_id` in asks or comments: the graph casts that value to UUID.

