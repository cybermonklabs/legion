---
title: Dispatch application assembly
parent: dispatch-server
depends_on: [dispatch-lib, dispatch-platform, dispatch-projects, dispatch-identity, dispatch-github, dispatch-graph, dispatch-issues, dispatch-documents, dispatch-architecture, dispatch-priorities, dispatch-deploys, dispatch-delivery, dispatch-store, dispatch-legion, dispatch-asks, dispatch-posts, dispatch-checks, dispatch-agents, dispatch-search, dispatch-going, dispatch-usecases, dispatch-api, dispatch-model, envoy-listener, clock, contracts, weborigin, dispatch-web]
paths:
  - packages/envoy/cmd/dispatch
  - packages/envoy/cmd/dispatch-seed
  - packages/envoy/internal/dispatch/app
  - packages/envoy/internal/dispatch/api/apitest
  - packages/envoy/internal/dispatch/cmd/seed-issue-shape
---

`startupState.startGitHubLoops` starts the merge-state reader with the process's shared GitHub rate counter and database-backed rate limits.
Each reader opens the listener's dedicated merge-state bucket and services only owed reads with live subscription interest.

