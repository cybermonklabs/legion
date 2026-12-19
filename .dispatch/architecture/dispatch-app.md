---
title: Dispatch application assembly
parent: dispatch-server
<<<<<<< 45bc301013dc8f1ed3c2244badc9bb5e4ee68b6f
depends_on: [dispatch-lib, dispatch-platform, dispatch-projects, dispatch-identity, dispatch-github, dispatch-graph, dispatch-issues, dispatch-documents, dispatch-architecture, dispatch-priorities, dispatch-deploys, dispatch-delivery, dispatch-store, dispatch-legion, dispatch-asks, dispatch-posts, dispatch-checks, dispatch-agents, dispatch-search, dispatch-going, dispatch-usecases, dispatch-api, dispatch-model, envoy-listener, clock, contracts, weborigin, dispatch-web, envoy, envoy-ci-evidence, dispatch-refs, dispatch-pmdoc, dispatch-text]
=======
depends_on: {dispatch-lib: build, dispatch-platform: build, dispatch-projects: build, dispatch-identity: build, dispatch-github: build, dispatch-graph: build, dispatch-issues: build, dispatch-documents: build, dispatch-architecture: build, dispatch-priorities: build, dispatch-deploys: build, dispatch-delivery: build, dispatch-store: build, dispatch-legion: build, dispatch-asks: build, dispatch-posts: build, dispatch-checks: build, dispatch-agents: build, dispatch-search: build, dispatch-going: build, dispatch-usecases: build, dispatch-api: build, dispatch-model: build, envoy-listener: build, clock: build, contracts: build, weborigin: build, dispatch-web: runtime, envoy: build, envoy-ci-evidence: build, dispatch-refs: build}
>>>>>>> 162b61e30f967444ede8e8b9fc45cd9d321f3d83
paths:
  - packages/envoy/cmd/dispatch
  - packages/envoy/cmd/dispatch-seed
  - packages/envoy/cmd/dispatch-write-counts-test
  - packages/envoy/cmd/merge-bot-check
  - packages/envoy/internal/dispatch/app
  - packages/envoy/internal/dispatch/issuerecords
  - packages/envoy/internal/dispatch/api/apitest
  - packages/envoy/internal/dispatch/cmd/seed-issue-shape
  - packages/envoy/internal/dispatch/refs/blocktexttest
---
