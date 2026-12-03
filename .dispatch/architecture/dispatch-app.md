---
title: Dispatch application assembly
parent: dispatch-server
depends_on: [dispatch-lib, dispatch-platform, dispatch-projects, dispatch-identity, dispatch-github, dispatch-graph, dispatch-issues, dispatch-documents, dispatch-architecture, dispatch-priorities, dispatch-deploys, dispatch-legion, dispatch-asks, dispatch-posts, dispatch-checks, dispatch-agents, dispatch-search, dispatch-going, dispatch-usecases, dispatch-api, dispatch-model]
paths:
  - packages/envoy/cmd/dispatch
  - packages/envoy/cmd/dispatch-seed
  - packages/envoy/internal/dispatch/app
  - packages/envoy/internal/dispatch/api/apitest
  - packages/envoy/internal/dispatch/cmd/seed-issue-shape
---
The app module assembles the Dispatch server and owns the seed commands and tests that need the whole API.
Its layer in the module order is `app`, the top: it may import every module but `loadtest`, and no module imports it.
The server boots without the former document search, session title and embeddings project-key backfills.
It starts the search coverage recount after the process has joined the registry and started listening, without delaying readiness for the count.
