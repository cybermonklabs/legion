---
title: Dispatch application assembly
parent: dispatch-server
depends_on: [dispatch-lib, dispatch-platform, dispatch-projects, dispatch-identity, dispatch-github, dispatch-graph, dispatch-issues, dispatch-documents, dispatch-architecture, dispatch-priorities, dispatch-deploys, dispatch-delivery, dispatch-store, dispatch-legion, dispatch-asks, dispatch-posts, dispatch-checks, dispatch-agents, dispatch-search, dispatch-going, dispatch-usecases, dispatch-api, dispatch-model, envoy-listener, clock, contracts, weborigin, dispatch-web, envoy, envoy-ci-evidence, dispatch-refs, dispatch-auth, dispatch-docs, dispatch-duty, dispatch-embedqueue, dispatch-events, dispatch-hnsw-freeze, dispatch-outbox, dispatch-pmdoc, dispatch-redeliver, dispatch-text, dispatch-textversions]
paths:
  - packages/envoy/cmd/dispatch
  - packages/envoy/cmd/dispatch-seed
  - packages/envoy/cmd/merge-bot-check
  - packages/envoy/internal/dispatch/app
  - packages/envoy/internal/dispatch/issuerecords
  - packages/envoy/internal/dispatch/api/apitest
  - packages/envoy/internal/dispatch/cmd/seed-issue-shape
---
