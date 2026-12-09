---
title: Dispatch API handlers
parent: dispatch-server
depends_on: [contracts, envoy-listener, dispatch-lib, dispatch-platform, dispatch-live, dispatch-projects, dispatch-identity, dispatch-github, dispatch-graph, dispatch-issues, dispatch-documents, dispatch-architecture, dispatch-priorities, dispatch-deploys, dispatch-legion, dispatch-asks, dispatch-posts, dispatch-checks, dispatch-agents, dispatch-search, dispatch-going, dispatch-usecases, dispatch-model]
paths: [packages/envoy/internal/dispatch/api, packages/envoy/internal/dispatch/openapifiles, packages/envoy/internal/dispatch/reviewer]
---

The limited-token gate `refuseLimitedToken` runs ahead of scope, sign-in, idempotency and handler checks on every route of both versions and on `/ws/live`.
It takes the broker's `decideBrokerToken` result, or resolves a personal token or a CI job's own GitHub Actions token once (`resolveLimitableBearer`).
