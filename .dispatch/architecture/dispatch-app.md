---
title: Dispatch application assembly
parent: dispatch-server
depends_on:
  clock: build
  contracts: build
  dispatch-agents: build
  dispatch-api: build
  dispatch-architecture: build
  dispatch-asks: build
  dispatch-auth: build
  dispatch-checks: build
  dispatch-delivery: build
  dispatch-deploys: build
  dispatch-docs: build
  dispatch-documents: build
  dispatch-github: build
  dispatch-going: build
  dispatch-graph: build
  dispatch-identity: build
  dispatch-issues: build
  dispatch-legion: build
  dispatch-lib: build
  dispatch-model: build
  dispatch-platform: build
  dispatch-pmdoc: build
  dispatch-posts: build
  dispatch-priorities: build
  dispatch-projects: build
  dispatch-push: build
  dispatch-refs: build
  dispatch-search: build
  dispatch-store: build
  dispatch-telemetry: build
  dispatch-usecases: build
  dispatch-versions: build
  dispatch-web: runtime
  envoy: build
  envoy-ci-evidence: build
  envoy-eventline: build
  envoy-listener: build
  weborigin: build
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
