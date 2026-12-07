---
title: Dispatch API handlers
parent: dispatch-server
depends_on: [contracts, envoy-listener, dispatch-lib, dispatch-platform, dispatch-projects, dispatch-identity, dispatch-github, dispatch-graph, dispatch-issues, dispatch-documents, dispatch-architecture, dispatch-priorities, dispatch-deploys, dispatch-legion, dispatch-asks, dispatch-posts, dispatch-checks, dispatch-agents, dispatch-search, dispatch-going, dispatch-usecases, dispatch-model]
paths: [packages/envoy/internal/dispatch/api]
---
The keyed layer counts the bytes of each keyed request body as it reads them, by login and key, in the memory of the process reading it (`receivingBodies`, `request_key_received.go`).
`GET /api/v2/request-keys/{key}/received`, a row served at its `/api/v1` path too, answers the caller the key belongs to with that count for the newest body still active under the key.
EOF, a read error, Close, or the end of its request, if that comes first, removes that body's count, even while its handler still runs.
An upload's client asks it while its attempt waits, since the connection's buffers hold megabytes ahead of a slow line and the client's own view of its body stops long before Dispatch has it.
Another process, a body not begun or already ended, and another caller's key all answer `404 KEY_NOT_RECEIVING`, and a client so answered keeps the silence bound it had before the route, so no state is shared between processes.
