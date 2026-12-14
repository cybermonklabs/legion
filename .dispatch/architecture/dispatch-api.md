---
title: Dispatch API handlers
parent: dispatch-server
depends_on: [contracts, clock, envoy-listener, envoy-ci-evidence, claude-envoy-bridge, daemon, envoy-client, pi-envoy, pi-shared, dispatch-lib, dispatch-platform, dispatch-live, dispatch-projects, dispatch-identity, dispatch-github, dispatch-graph, dispatch-issues, dispatch-documents, dispatch-docs, dispatch-architecture, dispatch-priorities, dispatch-deploys, dispatch-delivery, dispatch-legion, dispatch-asks, dispatch-posts, dispatch-checks, dispatch-agents, dispatch-search, dispatch-going, dispatch-usecases, dispatch-model, dispatch-web]
paths: [packages/envoy/internal/dispatch/api, packages/envoy/internal/dispatch/openapifiles, packages/envoy/internal/dispatch/reviewer]
---

The v2 issue read returns the issue's pull request as `{repo, number, state, url}` or `null`, including when artifacts are excluded.
