---
title: Dispatch API handlers
parent: dispatch-server
depends_on: [contracts, envoy-listener, dispatch-lib, dispatch-platform, dispatch-live, dispatch-projects, dispatch-identity, dispatch-github, dispatch-graph, dispatch-issues, dispatch-documents, dispatch-architecture, dispatch-priorities, dispatch-deploys, dispatch-legion, dispatch-asks, dispatch-posts, dispatch-checks, dispatch-agents, dispatch-search, dispatch-going, dispatch-usecases, dispatch-model]
paths: [packages/envoy/internal/dispatch/api, packages/envoy/internal/dispatch/openapifiles, packages/envoy/internal/dispatch/reviewer]
---

The authenticated, read-only `/api/v2/merge-bot/staging` and
`/api/v2/merge-bot/tree-checks` routes declare the repository and UTC-day query.
Both answer 501 while their report handlers are unimplemented; the OpenAPI entries
describe that response.
