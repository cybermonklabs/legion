---
title: Dispatch API handlers
parent: dispatch-server
depends_on: [contracts, clock, envoy-listener, envoy-ci-evidence, claude-envoy-bridge, daemon, envoy-client, pi-envoy, pi-shared, dispatch-lib, dispatch-platform, dispatch-live, dispatch-projects, dispatch-identity, dispatch-github, dispatch-graph, dispatch-issues, dispatch-documents, dispatch-docs, dispatch-pmdoc, dispatch-architecture, dispatch-priorities, dispatch-deploys, dispatch-delivery, dispatch-store, dispatch-legion, dispatch-asks, dispatch-posts, dispatch-checks, dispatch-agents, dispatch-search, dispatch-going, dispatch-usecases, dispatch-model, dispatch-versions, dispatch-web, dispatch-refs]
paths: [packages/envoy/internal/dispatch/api, packages/envoy/internal/dispatch/draftstream, packages/envoy/internal/dispatch/inbox, packages/envoy/internal/dispatch/openapifiles, packages/envoy/internal/dispatch/reviewer]
---

The `api` package assembles and mounts the route catalogue. Route packages provide the HTTP handlers and their row declarations. For example, `api/conversation` owns inbox counts and receives caller lookup and project access from `api`. Route packages do not import the root assembly.
