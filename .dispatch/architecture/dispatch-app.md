---
title: Dispatch application assembly
parent: dispatch-server
depends_on: [envoy, dispatch-lib, dispatch-platform, dispatch-projects, dispatch-identity, dispatch-github, dispatch-graph, dispatch-refs, dispatch-issues, dispatch-documents, dispatch-architecture, dispatch-priorities, dispatch-deploys, dispatch-delivery, dispatch-store, dispatch-legion, dispatch-asks, dispatch-posts, dispatch-checks, dispatch-agents, dispatch-search, dispatch-going, dispatch-usecases, dispatch-api, dispatch-model]
paths:
  - packages/envoy/cmd/dispatch
  - packages/envoy/cmd/merge-bot-check
  - packages/envoy/cmd/dispatch-seed
  - packages/envoy/internal/dispatch/app
  - packages/envoy/internal/dispatch/api/apitest
  - packages/envoy/internal/dispatch/cmd/seed-issue-shape
---

`newMergeBot` constructs one record store and one GitHub read adapter, then wires
each through the print/outcome, staging and tree-check interfaces. Each loop and
report keeps only the operations it consumes.
