---
title: Dispatch application assembly
parent: dispatch-server
depends_on: [dispatch-lib, dispatch-platform, dispatch-projects, dispatch-identity, dispatch-github, dispatch-graph, dispatch-issues, dispatch-documents, dispatch-architecture, dispatch-priorities, dispatch-deploys, dispatch-delivery, dispatch-store, dispatch-legion, dispatch-asks, dispatch-posts, dispatch-checks, dispatch-agents, dispatch-search, dispatch-going, dispatch-usecases, dispatch-api, dispatch-model, envoy-listener, clock, contracts, weborigin, dispatch-web, envoy, envoy-ci-evidence, dispatch-refs, dispatch-versions, dispatch-telemetry]
paths:
  - packages/envoy/cmd/dispatch
  - packages/envoy/cmd/dispatch-migrate
  - packages/envoy/cmd/dispatch-seed
  - packages/envoy/cmd/dispatch-write-counts-test
  - packages/envoy/cmd/merge-bot-check
  - packages/envoy/going/eval
  - packages/envoy/internal/dispatch/app
  - packages/envoy/internal/dispatch/routes
  - packages/envoy/internal/dispatch/dashboard
  - packages/envoy/internal/dispatch/issuerecords
  - packages/envoy/internal/dispatch/api/apitest
  - packages/envoy/internal/dispatch/telemetry/telemetrytest
  - packages/envoy/internal/dispatch/cmd/seed-issue-shape
---
