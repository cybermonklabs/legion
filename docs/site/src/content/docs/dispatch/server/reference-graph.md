---
title: Reference graph
---
## Reference graph

```bash
DATABASE_URL=postgres://... envoy-dispatch rebuild-refs
```

It reads `DISPATCH_SERVER_URL`, or `dispatch.serverUrl` in `envoy.json`, the same way the server does and refuses an empty value:
dashboard-URL mentions are recognised only against it and the addresses beside it, so an empty URL would drop them all.
It reads `DISPATCH_SERVED_ORIGINS` and `DISPATCH_FORMER_ORIGINS` too, and refuses before it opens the database what the server refuses at its start (`rebuildRefsOrigins`), so a link at a served or a former address keeps its edge.

