---
title: Dispatch application assembly
parent: dispatch-server
depends_on: {dispatch-lib: build, dispatch-platform: build, dispatch-projects: build, dispatch-identity: build, dispatch-github: build, dispatch-graph: build, dispatch-issues: build, dispatch-documents: build, dispatch-architecture: build, dispatch-priorities: build, dispatch-deploys: build, dispatch-delivery: build, dispatch-store: build, dispatch-push: build, dispatch-legion: build, dispatch-asks: build, dispatch-posts: build, dispatch-checks: build, dispatch-agents: build, dispatch-search: build, dispatch-going: build, dispatch-usecases: build, dispatch-api: build, dispatch-model: build, envoy-listener: build, clock: build, contracts: build, weborigin: build, dispatch-web: runtime, envoy: build, envoy-ci-evidence: build, dispatch-refs: build, dispatch-versions: build, dispatch-telemetry: build, dispatch-auth: build, dispatch-docs: build, dispatch-duty: build, dispatch-embedqueue: build, dispatch-events: build, dispatch-hnsw-freeze: build, dispatch-outbox: build, dispatch-pmdoc: build, dispatch-redeliver: build, dispatch-text: build, dispatch-textversions: build, pgmigrate: build}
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
  - packages/envoy/internal/dispatch/apptest
  - packages/envoy/internal/dispatch/telemetry/telemetrytest
  - packages/envoy/internal/dispatch/cmd/seed-issue-shape
---
