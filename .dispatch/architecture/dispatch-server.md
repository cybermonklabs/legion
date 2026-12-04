---
title: Dispatch server
parent: envoy
depends_on: {envoy-listener: build, dispatch-api: build, dispatch-architecture: build, dispatch-auth: build, dispatch-delivery: build, dispatch-docs: build, dispatch-duty: build, dispatch-embedqueue: build, dispatch-events: build, dispatch-legion: build, dispatch-model: build, dispatch-outbox: build, dispatch-redeliver: build, dispatch-refs: build, dispatch-store: build, dispatch-textversions: build}
paths: [packages/envoy/cmd/dispatch, packages/envoy/internal/dispatch/routes]
---
`cmd/dispatch` is the composition root of the Dispatch server: it reads its boot configuration from the environment, assembles the server and starts its background loops. `internal/dispatch/routes` is the router. It mounts the API (`api.Register`), the `/auth/` routes, the GitHub proxy and the files of the dashboard.
